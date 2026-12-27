package targets_manager

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/collector/managers/testutil"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/grpctunnel/tunnel"
)

// After the subscriptions watch ends, reconcileSubscriptions must remove the
// subscriptions deleted while it was down, apply new and changed ones, and
// leave unchanged ones running.
func TestReconcileSubscriptions_syncsWithStore(t *testing.T) {
	tm := newTargetsTestManager(t)
	ctx := context.Background()
	sub := func(name, mode string) *types.SubscriptionConfig {
		return &types.SubscriptionConfig{Name: name, Paths: []string{"/"}, Mode: mode}
	}
	same := sub("same", "STREAM")
	tm.subscriptions["same"] = sub("same", "STREAM")
	tm.subscriptions["changed"] = sub("changed", "STREAM")
	tm.subscriptions["gone"] = sub("gone", "STREAM")
	sameBefore := tm.subscriptions["same"]
	for name, cfg := range map[string]*types.SubscriptionConfig{
		"same":    same,
		"changed": sub("changed", "ONCE"),
		"new":     sub("new", "STREAM"),
	} {
		if _, err := tm.store.Config.Set(ctx, "subscriptions", name, cfg); err != nil {
			t.Fatal(err)
		}
	}

	tm.reconcileSubscriptions()

	if _, ok := tm.subscriptions["gone"]; ok {
		t.Error("subscription deleted from the store is still known")
	}
	if got := tm.subscriptions["changed"]; got == nil || got.Mode != "ONCE" {
		t.Errorf("changed subscription = %+v, want mode ONCE", got)
	}
	if tm.subscriptions["new"] == nil {
		t.Error("new subscription was not applied")
	}
	if tm.subscriptions["same"] != sameBefore {
		t.Error("unchanged subscription was re-applied")
	}
}

// apply must not write into the subscription config it reads from the store:
// the store, its readers and watchers share that value.
func TestApply_doesNotMutateStoredSubscription(t *testing.T) {
	tm := newTargetsTestManager(t)
	ctx := context.Background()
	stored := &types.SubscriptionConfig{Paths: []string{"/"}, Mode: "STREAM"} // Name left empty on purpose
	if _, err := tm.store.Config.Set(ctx, "subscriptions", "ifaces", stored); err != nil {
		t.Fatal(err)
	}
	seedSubscription(t, tm.store, "other")
	mt := newManagedTarget("sw1", &types.TargetConfig{Name: "sw1", Address: "127.0.0.1:1", Subscriptions: []string{"other"}}, nil)
	mt.appliedSubscriptions = []string{"other"}
	tm.targets["sw1"] = mt

	tm.apply("sw1", &types.TargetConfig{Name: "sw1", Address: "127.0.0.1:1", Subscriptions: []string{"other", "ifaces"}})

	if stored.Name != "" {
		t.Errorf("stored subscription was mutated: Name = %q", stored.Name)
	}
	tm.remove("sw1")
}

// With a watch buffer of 1, concurrent writers overflow the subscriptions
// watch over and over. Once they stop, the manager's subscriptions must match
// the store, including deletes made while a watch was down.
func TestTargetsManager_subscriptionsOverflowStressConverges(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test")
	}
	t.Setenv(collstore.WatchBufferSizeEnv, "1")
	st := testutil.NewTestStore(t)
	tm, _, _ := startTargetsManager(t, st)

	const names, writers, ops = 24, 4, 1500
	var ww sync.WaitGroup
	for w := range writers {
		ww.Add(1)
		go func() {
			defer ww.Done()
			r := rand.New(rand.NewPCG(uint64(w), 2))
			ctx := context.Background()
			for range ops {
				name := fmt.Sprintf("sub%02d", r.IntN(names))
				if r.IntN(3) == 0 {
					_, _, _ = st.Config.Delete(ctx, "subscriptions", name)
					continue
				}
				_, _ = st.Config.Set(ctx, "subscriptions", name, &types.SubscriptionConfig{
					Name: name, Paths: []string{fmt.Sprintf("/p%d", r.IntN(5))}, Mode: "STREAM",
				})
			}
		}()
	}
	ww.Wait()

	diff := func() string {
		want, err := st.Config.List(context.Background(), "subscriptions")
		if err != nil {
			return err.Error()
		}
		tm.mu.RLock()
		defer tm.mu.RUnlock()
		if len(tm.subscriptions) != len(want) {
			return fmt.Sprintf("%d subscriptions known, %d stored", len(tm.subscriptions), len(want))
		}
		for name, obj := range want {
			have, ok := tm.subscriptions[name]
			if !ok {
				return name + " missing"
			}
			if !reflect.DeepEqual(*have, *obj.(*types.SubscriptionConfig)) {
				return fmt.Sprintf("%s: have %+v, stored %+v", name, *have, obj)
			}
		}
		return ""
	}
	deadline := time.Now().Add(10 * time.Second)
	var d string
	for time.Now().Before(deadline) {
		if d = diff(); d == "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("manager did not converge on the store: %s", d)
}

// With a watch buffer of 1 and no periodic reconcile, targets and assignments
// changed while a watch was down must still be picked up.
func TestTargetsManager_targetsOverflowStressConverges(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test")
	}
	t.Setenv(collstore.WatchBufferSizeEnv, "1")
	tm := startClusteredTargetsManager(t, testutil.NewFakeLocker(), time.Hour)
	st := tm.store
	const names, writers, ops = 24, 4, 200
	var ww sync.WaitGroup
	for w := range writers {
		ww.Add(1)
		go func() {
			defer ww.Done()
			r := rand.New(rand.NewPCG(uint64(w), 3))
			ctx := context.Background()
			for range ops {
				name := fmt.Sprintf("t%02d", r.IntN(names))
				switch r.IntN(5) {
				case 0:
					_, _, _ = st.Config.Delete(ctx, "targets", name)
				case 1:
					_, _, _ = st.Config.Delete(ctx, "assignments", name)
				case 2:
					_, _ = st.Config.Set(ctx, "assignments", name, map[string]string{"target": name})
				default:
					_, _ = st.Config.Set(ctx, "targets", name, &types.TargetConfig{
						Name: name, Address: "127.0.0.1:1", Timeout: time.Second,
						Subscriptions: []string{"ifaces"}, Outputs: []string{fmt.Sprint(r.IntN(5))},
					})
				}
			}
		}()
	}
	ww.Wait()

	diff := func() string {
		ctx := context.Background()
		cfgs, _ := st.Config.List(ctx, "targets")
		assigned, _ := st.Config.List(ctx, "assignments")
		want := 0
		for name, cfg := range cfgs {
			if _, ok := assigned[name]; !ok {
				continue
			}
			want++
			mt := tm.Lookup(name)
			if mt == nil {
				return name + " is configured and assigned but not running"
			}
			mt.RLock()
			same := mt.T.Config.Equal(cfg.(*types.TargetConfig))
			mt.RUnlock()
			if !same {
				return name + " runs an old config"
			}
		}
		running := 0
		tm.ForEach(func(*ManagedTarget) { running++ })
		if running != want {
			return fmt.Sprintf("%d targets running, want %d", running, want)
		}
		return ""
	}
	var d string
	if !eventually(20*time.Second, func() bool { d = diff(); return d == "" }) {
		t.Fatalf("manager did not converge on the store: %s", d)
	}
}

// A match rule changed while the watch was down must be applied to targets
// that are already connected.
func TestTunnelServer_matchesOverflowReconciles(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "1")
	st := testutil.NewTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := st.Config.Set(ctx, "global-flags", "global-flags", config.GlobalFlags{}); err != nil {
		t.Fatal(err)
	}
	ts := &tunnelServer{
		store: st.Config, logger: slog.New(slog.DiscardHandler), ctx: ctx,
		connectedTargets: map[string]tunnel.Target{"r1": {ID: "r1", Type: "GNMI"}},
	}
	ch, err := st.Config.Watch(ctx, "tunnel-target-matches", collstore.WatchBufferOption())
	if err != nil {
		t.Fatal(err)
	}
	// Overflow the watch before anything reads it.
	set := func(id string, i int) {
		if _, err := st.Config.Set(ctx, "tunnel-target-matches", id, &config.TunnelTargetMatch{
			ID: "^" + id + "$", Type: "GNMI", Config: types.TargetConfig{Outputs: []string{fmt.Sprint(i)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		set("other", i)
	}
	set("r1", 1)
	done := make(chan struct{})
	go func() { defer close(done); ts.watchTunnelTargetMatches(ctx, ch) }()
	has := func() bool { _, ok, _ := st.Config.Get(ctx, "targets", "r1"); return ok }
	if !eventually(5*time.Second, has) {
		t.Fatal("connected target was not matched after the overflow")
	}
	// The restarted watch must deliver later changes.
	if _, _, err := st.Config.Delete(ctx, "tunnel-target-matches", "r1"); err != nil {
		t.Fatal(err)
	}
	if !eventually(5*time.Second, func() bool { return !has() }) {
		t.Fatal("target kept after its rule was deleted")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not stop")
	}
}
