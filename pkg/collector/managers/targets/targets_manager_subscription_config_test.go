package targets_manager

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
)

// defaultedSubscriptions returns configs that leave out every value that is
// filled in when a subscription starts, with no name either.
func defaultedSubscriptions() map[string]*types.SubscriptionConfig {
	encoding := ""
	return map[string]*types.SubscriptionConfig{
		"paths": {Paths: []string{"/a"}, Encoding: &encoding},
		"nested": {StreamSubscriptions: []*types.SubscriptionConfig{
			{Paths: []string{"/b"}},
			{Paths: []string{"/c"}},
		}},
	}
}

func storeSubscriptions(t *testing.T, tm *TargetsManager, subs map[string]*types.SubscriptionConfig) {
	t.Helper()
	for name, sub := range subs {
		if _, err := tm.store.Config.Set(context.Background(), "subscriptions", name, sub); err != nil {
			t.Fatal(err)
		}
	}
}

// Starting subscriptions must leave the stored configs as they were set. The
// store, its readers, watchers and all targets share them.
func TestStartSubscription_doesNotMutateStoredConfig(t *testing.T) {
	for name, run := range map[string]func(tm *TargetsManager, cfg *types.TargetConfig){
		// The target event is handled before the subscription events: start
		// reads the configs from the store.
		"start from store": func(tm *TargetsManager, cfg *types.TargetConfig) {
			cfg.Subscriptions = []string{"paths", "nested"}
			tm.apply(cfg.Name, cfg)
		},
		"subscriptions first": func(tm *TargetsManager, cfg *types.TargetConfig) {
			tm.reconcileSubscriptions()
			tm.apply(cfg.Name, cfg)
		},
		"target first": func(tm *TargetsManager, cfg *types.TargetConfig) {
			tm.apply(cfg.Name, cfg)
			tm.reconcileSubscriptions()
		},
		"added to a running target": func(tm *TargetsManager, cfg *types.TargetConfig) {
			seedSubscription(t, tm.store, "other")
			cfg.Subscriptions = []string{"other"}
			tm.apply(cfg.Name, cfg)
			updated := cfg.DeepCopy()
			updated.Subscriptions = []string{"other", "paths", "nested"}
			tm.apply(cfg.Name, updated)
		},
	} {
		t.Run(name, func(t *testing.T) {
			tm := newTargetsTestManager(t)
			t.Cleanup(func() { tm.remove("t1") })
			stored := defaultedSubscriptions()
			storeSubscriptions(t, tm, stored)
			addr := freeAddr(t)
			serveStreamGNMI(t, addr, newStreamServer())

			run(tm, retryTestConfig("t1", addr))

			mt := tm.Lookup("t1")
			for name, want := range defaultedSubscriptions() {
				if !hasReader(mt, name) {
					t.Errorf("subscription %q was not started", name)
				}
				if !reflect.DeepEqual(stored[name], want) {
					t.Errorf("stored subscription %q = %v, want %v", name, stored[name], want)
				}
			}
		})
	}
}

// A subscription that relies on defaults is unchanged as long as its stored
// config is: reconcile must not restart it.
func TestReconcileSubscriptions_keepsDefaultedSubscriptionRunning(t *testing.T) {
	tm := newTargetsTestManager(t)
	t.Cleanup(func() { tm.remove("t1") })
	storeSubscriptions(t, tm, defaultedSubscriptions())
	addr := freeAddr(t)
	serveStreamGNMI(t, addr, newStreamServer())
	tm.reconcileSubscriptions()
	tm.apply("t1", retryTestConfig("t1", addr))

	mt := tm.Lookup("t1")
	reader := func(name string) chan struct{} {
		mt.mu.Lock()
		defer mt.mu.Unlock()
		return mt.readersDone[name]
	}
	before := map[string]chan struct{}{"paths": reader("paths"), "nested": reader("nested")}
	tm.reconcileSubscriptions()
	for name, done := range before {
		if done == nil || reader(name) != done {
			t.Errorf("unchanged subscription %q was restarted", name)
		}
	}
}

// Targets starting at the same time, as retries do, read the same configs.
// Run with -race.
func TestStartSubscription_concurrentTargetsShareConfig(t *testing.T) {
	tm := newTargetsTestManager(t)
	storeSubscriptions(t, tm, defaultedSubscriptions())
	tm.reconcileSubscriptions()
	addr := freeAddr(t)
	serveStreamGNMI(t, addr, newStreamServer())
	var wg sync.WaitGroup
	for i := range 4 {
		name := fmt.Sprintf("t%d", i)
		t.Cleanup(func() { tm.remove(name) })
		wg.Add(1)
		go func() {
			defer wg.Done()
			tm.apply(name, retryTestConfig(name, addr))
		}()
	}
	wg.Wait()
	for i := range 4 {
		waitForState(t, tm, fmt.Sprintf("t%d", i), collstore.StateRunning, 5*time.Second)
	}
}
