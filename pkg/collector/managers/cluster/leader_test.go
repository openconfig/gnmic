package cluster_manager

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/collector/managers/testutil"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
)

type fakeMembership struct {
	members map[string]*Member
	ch      chan map[string]*Member
}

func (f *fakeMembership) Register(context.Context, string, *Registration) (func() error, error) {
	return func() error { return nil }, nil
}
func (f *fakeMembership) GetMembers(context.Context) (map[string]*Member, error) {
	return maps.Clone(f.members), nil
}
func (f *fakeMembership) Watch(context.Context) (<-chan map[string]*Member, func(), error) {
	return f.ch, func() {}, nil
}

// memberAPI records the target deletes the leader sends to a member. The first
// request can be held to stall the leader loop.
type memberAPI struct {
	mu      sync.Mutex
	deleted map[string]int
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (m *memberAPI) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	if m.entered != nil {
		m.once.Do(func() { close(m.entered); <-m.release })
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleted[path.Base(r.URL.Path)]++
}

func (m *memberAPI) got(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleted[name] > 0
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startLeader(t *testing.T, api *memberAPI, targets ...string) (*collstore.Store, *captureAssigner) {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	st := testutil.NewTestStore(t)
	for _, name := range targets {
		if _, err := st.Config.Set(context.Background(), "targets", name, map[string]any{"name": name}); err != nil {
			t.Fatal(err)
		}
	}
	ca := &captureAssigner{}
	cm := NewClusterManager(st, nil)
	cm.logger = slog.New(slog.DiscardHandler)
	// The periodic reconcile is out of reach, so only events and the watch
	// restart can produce the expected calls.
	cm.clusteringConfig = &config.Clustering{ClusterName: "lab", InstanceName: "node1", TargetsWatchTimer: time.Hour}
	cm.locker = testutil.NewFakeLocker()
	cm.assigner = ca
	cm.membership = &fakeMembership{ch: make(chan map[string]*Member), members: map[string]*Member{
		"node1": {ID: "node1", Address: "127.0.0.1:1"},
		"node2": {ID: "node2", Address: strings.TrimPrefix(srv.URL, "http://")},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cm.runLeader(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runLeader did not return after cancel")
		}
	})
	return st, ca
}

func TestRunLeader_followsTargetEvents(t *testing.T) {
	api := &memberAPI{deleted: map[string]int{}}
	st, ca := startLeader(t, api, "seed")
	eventually(t, "the initial assignment", func() bool { return ca.snapshot()["seed"] != "" })
	ctx := context.Background()
	if _, err := st.Config.Set(ctx, "targets", "t1", map[string]any{"name": "t1"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "t1 to be assigned", func() bool { return ca.snapshot()["t1"] != "" })
	if _, _, err := st.Config.Delete(ctx, "targets", "t1"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "t1 to be deleted from node2", func() bool { return api.got("t1") })
}

// Creates and deletes lost to an overflow must still reach the other members.
func TestRunLeader_overflowRecoversCreatesAndDeletes(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "2")
	api := &memberAPI{deleted: map[string]int{}, entered: make(chan struct{}), release: make(chan struct{})}
	const n = 20
	seed := []string{"blocker"}
	for i := range n {
		seed = append(seed, fmt.Sprintf("old%02d", i))
	}
	st, ca := startLeader(t, api, seed...)
	eventually(t, "the initial assignment", func() bool { return len(ca.snapshot()) == len(seed) })

	ctx := context.Background()
	if _, _, err := st.Config.Delete(ctx, "targets", "blocker"); err != nil {
		t.Fatal(err)
	}
	<-api.entered
	for i := range n {
		if _, _, err := st.Config.Delete(ctx, "targets", fmt.Sprintf("old%02d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Config.Set(ctx, "targets", fmt.Sprintf("new%02d", i), map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	close(api.release)
	eventually(t, "lost creates to be assigned", func() bool {
		got := ca.snapshot()
		for i := range n {
			if got[fmt.Sprintf("new%02d", i)] == "" {
				return false
			}
		}
		return true
	})
	eventually(t, "lost deletes to reach node2", func() bool {
		for i := range n {
			if !api.got(fmt.Sprintf("old%02d", i)) {
				return false
			}
		}
		return true
	})
}
