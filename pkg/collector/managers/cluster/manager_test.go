package cluster_manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/collector/managers/testutil"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/lockers"
)

// lockAssigner moves target locks the way members do when they receive an
// assignment, so the manager sees the result of its own decisions.
type lockAssigner struct {
	fl *testutil.FakeLocker
	mu sync.Mutex
	// unassigned lists targets in the order they were released
	unassigned []string
}

func (a *lockAssigner) Assign(_ context.Context, m map[string]*Member) error {
	for name, member := range m {
		a.fl.SetLock(targetLockKey(name, "lab"), member.ID)
	}
	return nil
}

func (a *lockAssigner) Unassign(ctx context.Context, _ *Member, targets ...string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, name := range targets {
		_ = a.fl.Unlock(ctx, targetLockKey(name, "lab"))
		a.unassigned = append(a.unassigned, name)
	}
	return nil
}

func newLockedCluster(t *testing.T, loads map[string]int) (*ClusterManager, *lockAssigner) {
	t.Helper()
	fl := testutil.NewFakeLocker()
	cm := NewClusterManager(testutil.NewTestStore(t), nil)
	cm.logger = slog.New(slog.DiscardHandler)
	cm.clusteringConfig = &config.Clustering{ClusterName: "lab", InstanceName: "node1"}
	cm.locker = fl
	a := &lockAssigner{fl: fl}
	cm.assigner = a
	for id, n := range loads {
		cm.members[id] = &Member{ID: id, Address: id + ":1"}
		for i := range n {
			fl.SetLock(targetLockKey(fmt.Sprintf("%s-t%d", id, i), "lab"), id)
		}
	}
	return cm, a
}

func memberLoads(t *testing.T, cm *ClusterManager) map[string]int {
	t.Helper()
	m, err := cm.GetInstanceToTargetsMapping(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for id, targets := range m {
		out[id] = len(targets)
	}
	return out
}

func TestRebalance_plan(t *testing.T) {
	tests := []struct {
		name  string
		loads []int64
	}{
		{"balanced", []int64{3, 3, 3}},
		{"off by one is balanced", []int64{4, 3, 3}},
		{"one empty member", []int64{6, 6, 0}},
		{"all on one", []int64{10, 0, 0}},
		{"two donors two receivers", []int64{7, 5, 0, 0}},
		{"no targets", []int64{0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			members := map[string]*Member{}
			owner := map[string]string{}
			var total int64
			for i, load := range tt.loads {
				id := fmt.Sprintf("n%d", i)
				m := &Member{ID: id, Load: load}
				for j := range load {
					name := fmt.Sprintf("%s-%d", id, j)
					m.Targets = append(m.Targets, name)
					owner[name] = id
				}
				members[id] = m
				total += load
			}
			for name, dst := range rebalance(members) {
				if owner[name] == dst.ID {
					t.Errorf("%s moved to its current owner", name)
				}
				owner[name] = dst.ID
			}
			got := map[string]int64{}
			for _, id := range owner {
				got[id]++
			}
			base := total / int64(len(members))
			for id := range members {
				if got[id] < base || got[id] > base+1 {
					t.Errorf("%s ends with %d targets, want %d or %d", id, got[id], base, base+1)
				}
			}
		})
	}
	if got := rebalance(nil); got != nil {
		t.Errorf("rebalance(nil) = %v", got)
	}
}

func TestRebalanceTargetsV2_balancesAndRefusesConcurrentRuns(t *testing.T) {
	cm, _ := newLockedCluster(t, map[string]int{"node1": 8, "node2": 0})
	if !cm.rebalancingSem.TryAcquire(1) {
		t.Fatal("semaphore busy")
	}
	if err := cm.RebalanceTargetsV2(); err == nil {
		t.Fatal("a second rebalance started while one was running")
	}
	cm.rebalancingSem.Release(1)
	if err := cm.RebalanceTargetsV2(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "4 targets on each member", func() bool {
		l := memberLoads(t, cm)
		return l["node1"] == 4 && l["node2"] == 4
	})
}

func TestDrainMember(t *testing.T) {
	cm, a := newLockedCluster(t, map[string]int{"node1": 1, "node2": 5, "node3": 0})
	if err := cm.DrainMember(context.Background(), "node2"); err != nil {
		t.Fatal(err)
	}
	l := memberLoads(t, cm)
	if l["node2"] != 0 || l["node1"] != 3 || l["node3"] != 3 {
		t.Errorf("loads after drain = %v, want node1 and node3 at 3", l)
	}
	if len(a.unassigned) != 5 {
		t.Errorf("unassigned %v, want node2's 5 targets", a.unassigned)
	}
	if err := cm.DrainMember(context.Background(), "nobody"); err == nil {
		t.Error("draining an unknown member succeeded")
	}
	if err := cm.DrainMember(context.Background(), "node2"); err != nil {
		t.Errorf("draining an empty member: %v", err)
	}
}

func TestGetMembers_countsLocksOfKnownMembers(t *testing.T) {
	cm, _ := newLockedCluster(t, map[string]int{"node1": 2, "node2": 0})
	cm.locker.(*testutil.FakeLocker).SetLock(targetLockKey("stray", "lab"), "departed")
	members, err := cm.GetMembers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members["node1"].Load != 2 || members["node2"].Load != 0 {
		t.Errorf("members = %v", members)
	}
	if got := cm.getMostLoadedMember(members); got.ID != "node1" {
		t.Errorf("most loaded = %s", got)
	}
	if got := cm.getLeastLoadedMember(members); got.ID != "node2" {
		t.Errorf("least loaded = %s", got)
	}
	cm.members = nil
	if _, err := cm.GetMembers(context.Background()); err == nil {
		t.Error("no error without members")
	}
}

func TestRestAssigner_unassign(t *testing.T) {
	var got assignmentConfig
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	a := newAssigner(testutil.NewTestStore(t), srv.Client())
	m := &Member{ID: "node1", Address: strings.TrimPrefix(srv.URL, "http://")}
	if err := a.Unassign(context.Background(), m, "t1", "t2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Unassignments, []string{"t1", "t2"}) {
		t.Errorf("unassignments = %v", got.Unassignments)
	}
	status = http.StatusInternalServerError
	if err := a.Unassign(context.Background(), m, "t1"); err == nil {
		t.Error("Unassign ignored a 500")
	}
	if err := a.Assign(context.Background(), map[string]*Member{"t1": m}); err == nil {
		t.Error("Assign ignored a 500")
	}
	if err := a.Unassign(context.Background(), &Member{ID: "x"}, "t1"); err == nil {
		t.Error("Unassign accepted a member without an address")
	}
}

// serviceLocker adds service discovery to the fake locker.
type serviceLocker struct {
	*testutil.FakeLocker
	services []*lockers.Service
	push     chan []*lockers.Service

	mu           sync.Mutex
	registered   *lockers.ServiceRegistration
	deregistered []string
}

func (l *serviceLocker) GetServices(context.Context, string, []string) ([]*lockers.Service, error) {
	return l.services, nil
}

func (l *serviceLocker) WatchServices(ctx context.Context, _ string, _ []string, ch chan<- []*lockers.Service, _ time.Duration) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case s := <-l.push:
			select {
			case ch <- s:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (l *serviceLocker) Register(_ context.Context, r *lockers.ServiceRegistration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.registered = r
	return nil
}

func (l *serviceLocker) Deregister(id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deregistered = append(l.deregistered, id)
	return nil
}

// Cancelling the watch while an update is on its way, as a leader that steps
// down does, used to panic with "send on closed channel".
func TestMembership_cancelDuringUpdate(t *testing.T) {
	l := &serviceLocker{FakeLocker: testutil.NewFakeLocker(), push: make(chan []*lockers.Service)}
	m := NewMembership(l, &config.Clustering{ClusterName: "lab"}, slog.New(slog.DiscardHandler))
	for range 5000 {
		ch, cancel, err := m.Watch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		l.push <- []*lockers.Service{{ID: "node1", Address: "a:1"}}
		cancel()
		for range ch { // ends once the sender has closed it
		}
	}
}

func TestMembership(t *testing.T) {
	l := &serviceLocker{
		FakeLocker: testutil.NewFakeLocker(),
		push:       make(chan []*lockers.Service),
		services:   []*lockers.Service{{ID: "node1", Address: "a:1", Tags: []string{"x=y"}}},
	}
	m := NewMembership(l, &config.Clustering{ClusterName: "lab"}, slog.New(slog.DiscardHandler))
	got, err := m.GetMembers(context.Background())
	if err != nil || got["node1"] == nil || got["node1"].Address != "a:1" {
		t.Fatalf("GetMembers = %v, %v", got, err)
	}

	dereg, err := m.Register(context.Background(), "lab", &Registration{ID: "node1", Address: "a", Port: 1})
	if err != nil {
		t.Fatal(err)
	}
	if l.registered.Name != "lab-gnmic-api" || l.registered.ID != "node1" {
		t.Errorf("registered %+v", l.registered)
	}
	if err := dereg(); err != nil || !slices.Equal(l.deregistered, []string{"node1"}) {
		t.Errorf("deregistered %v, %v", l.deregistered, err)
	}

	ch, cancel, err := m.Watch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	l.push <- []*lockers.Service{{ID: "node2", Address: "b:1"}}
	select {
	case members := <-ch:
		if len(members) != 1 || members["node2"] == nil {
			t.Errorf("members = %v", members)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no membership update")
	}
	cancel()
	if _, ok := <-ch; ok {
		t.Error("channel still open after cancel")
	}
}

func TestElection_lossIsObserved(t *testing.T) {
	lose := map[string]func(*testing.T, *election, *testutil.FakeLocker){
		"lock gone": func(_ *testing.T, _ *election, fl *testutil.FakeLocker) {
			_ = fl.Unlock(context.Background(), "gnmic/lab/leader")
		},
		"another holder": func(_ *testing.T, _ *election, fl *testutil.FakeLocker) {
			fl.SetLock("gnmic/lab/leader", "node2")
		},
		"withdraw": func(t *testing.T, e *election, _ *testutil.FakeLocker) {
			if err := e.Withdraw(); err != nil {
				t.Error(err)
			}
		},
	}
	for name, f := range lose {
		t.Run(name, func(t *testing.T) {
			fl := testutil.NewFakeLocker()
			el, err := NewElection(fl, &config.Clustering{ClusterName: "lab", InstanceName: "node1",
				Locker: map[string]any{"session-ttl": "20ms"}}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := el.Campaign(ctx); err != nil {
				t.Fatal(err)
			}
			lost := el.Observe(ctx)
			f(t, el.(*election), fl)
			select {
			case <-lost:
			case <-ctx.Done():
				t.Fatal("loss was not signalled")
			}
		})
	}
}

func TestElection_campaignWaitsForTheLock(t *testing.T) {
	fl := testutil.NewFakeLocker()
	fl.SetLock("gnmic/lab/leader", "node2")
	el, err := NewElection(fl, &config.Clustering{ClusterName: "lab", InstanceName: "node1"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	won := make(chan error, 1)
	go func() { _, err := el.Campaign(ctx); won <- err }()
	select {
	case <-won:
		t.Fatal("won an election while another node held the lock")
	case <-time.After(50 * time.Millisecond):
	}
	_ = fl.Unlock(ctx, "gnmic/lab/leader")
	if err := <-won; err != nil {
		t.Fatal(err)
	}
	_ = el.Withdraw()

	short, stop := context.WithCancel(context.Background())
	stop()
	fl.SetLock("gnmic/lab/leader", "node2")
	if _, err := el.Campaign(short); err == nil {
		t.Error("Campaign ignored a cancelled context")
	}
}

func TestNewElection_sessionTTL(t *testing.T) {
	for name, ttl := range map[string]any{"not a string": 5, "unparsable": "x", "zero": "0s"} {
		if _, err := NewElection(nil, &config.Clustering{Locker: map[string]any{"session-ttl": ttl}}, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// Start, win the election, assign the configured targets, stop.
func TestClusterManager_lifecycle(t *testing.T) {
	assigned := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var c assignmentConfig
		_ = json.NewDecoder(r.Body).Decode(&c)
		for _, a := range c.Assignments {
			assigned <- a.Target
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	st := testutil.NewTestStore(t)
	ctx := context.Background()
	for _, e := range []struct {
		kind, key string
		v         any
	}{
		{"clustering", "clustering", &config.Clustering{ClusterName: "lab", InstanceName: "node1", TargetsWatchTimer: time.Hour, Locker: map[string]any{"session-ttl": "10s"}}},
		{"api-server", "api-server", &config.APIServer{Address: addr}},
		{"targets", "t1", map[string]any{"name": "t1"}},
	} {
		if _, err := st.Config.Set(ctx, e.kind, e.key, e.v); err != nil {
			t.Fatal(err)
		}
	}
	l := &serviceLocker{FakeLocker: testutil.NewFakeLocker(), services: []*lockers.Service{{ID: "node1", Address: addr}}}
	cm := NewClusterManager(st, nil)
	var wg sync.WaitGroup
	if err := cm.Start(ctx, l, &wg); err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-assigned:
		if name != "t1" {
			t.Errorf("assigned %q", name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the leader never assigned t1")
	}
	if ok, err := cm.IsLeader(ctx); err != nil || !ok {
		t.Errorf("IsLeader = %v, %v", ok, err)
	}
	if err := cm.Stop(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cluster manager goroutines did not stop")
	}
}
