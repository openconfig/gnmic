package targets_manager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/api/types"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// losableLocker is a contendedLocker whose locks can be lost, like a consul
// session that expired.
type losableLocker struct {
	*contendedLocker
	// keepDelay makes KeepLock slow, so a caller running it in a goroutine
	// of its own is overtaken by a stop and a new start.
	keepDelay time.Duration
	keepMu    sync.Mutex
	keeps     map[string][]chan error
}

func newLosableLocker() *losableLocker {
	return &losableLocker{contendedLocker: newContendedLocker("node1"), keeps: map[string][]chan error{}}
}

func (l *losableLocker) KeepLock(ctx context.Context, key string) (chan struct{}, chan error) {
	time.Sleep(l.keepDelay)
	done, errCh := make(chan struct{}), make(chan error, 1)
	l.keepMu.Lock()
	l.keeps[key] = append(l.keeps[key], errCh)
	l.keepMu.Unlock()
	return done, errCh
}

// lose drops key and reports it to the latest KeepLock call.
func (l *losableLocker) lose(key string) {
	l.release(key)
	l.keepMu.Lock()
	defer l.keepMu.Unlock()
	keeps := l.keeps[key]
	keeps[len(keeps)-1] <- errors.New("session expired")
}

func startAssignedTarget(t *testing.T, tm *TargetsManager, cfg *types.TargetConfig) {
	t.Helper()
	if _, err := tm.store.Config.Set(context.Background(), "targets", cfg.Name, cfg); err != nil {
		t.Fatal(err)
	}
	assignToSelf(t, tm, cfg.Name)
	waitForState(t, tm, cfg.Name, collstore.StateRunning, 5*time.Second)
}

// within fails the test if fn does not return in time.
func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %s", what, d)
	}
}

// A tunnel target used to crash the process when no tunnel server is
// configured: the dialer called a method of a nil server.
func TestStart_tunnelTargetWithoutTunnelServerFails(t *testing.T) {
	tm, _, _ := startTargetsManager(t, newTargetsTestManager(t).store)
	cfg := retryTestConfig("t1", "t1")
	cfg.TunnelTargetType = "GNMI_GNOI"
	if _, err := tm.store.Config.Set(context.Background(), "targets", "t1", cfg); err != nil {
		t.Fatal(err)
	}
	waitForState(t, tm, "t1", collstore.StateFailed, 5*time.Second)
	// also covers the probes of the retry loop
	time.Sleep(300 * time.Millisecond)
	if ts := tm.GetTargetState("t1"); !strings.Contains(ts.FailedReason, "no tunnel server") {
		t.Fatalf("failed reason %q does not mention the tunnel server", ts.FailedReason)
	}
}

// A device that never answers Capabilities must not hold the event loop for
// longer than the target's timeout.
func TestStart_capabilitiesTimeout(t *testing.T) {
	tm, _, _ := startTargetsManager(t, newTargetsTestManager(t).store)
	silent, good := freeAddr(t), freeAddr(t)
	srv := &hangingCapsServer{called: make(chan struct{}, 100)}
	serveGNMIServer(t, silent, srv)
	serveGNMI(t, good)

	cfg := retryTestConfig("silent", silent)
	cfg.Timeout = 300 * time.Millisecond
	ctx := context.Background()
	if _, err := tm.store.Config.Set(ctx, "targets", "silent", cfg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-srv.called:
	case <-time.After(5 * time.Second):
		t.Fatal("silent target never received a Capabilities request")
	}
	if _, err := tm.store.Config.Set(ctx, "targets", "good", retryTestConfig("good", good)); err != nil {
		t.Fatal(err)
	}
	waitForState(t, tm, "good", collstore.StateRunning, 3*time.Second)
	waitForState(t, tm, "silent", collstore.StateFailed, time.Second)
}

type hangingCapsServer struct {
	gnmi.UnimplementedGNMIServer
	called chan struct{}
}

func (s *hangingCapsServer) Capabilities(ctx context.Context, _ *gnmi.CapabilityRequest) (*gnmi.CapabilityResponse, error) {
	select {
	case s.called <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// ForEach used to hold tm.mu while fn waited for a target's lock. With a
// writer queued on tm.mu, the holder of that lock could never publish its
// state, so nothing in the manager could proceed.
func TestForEach_doesNotHoldManagerLock(t *testing.T) {
	tm := newTargetsTestManager(t)
	mt := newManagedTarget("t1", retryTestConfig("t1", "127.0.0.1:1"))
	tm.targets["t1"] = mt

	mt.Lock() // a start in progress
	inFn := make(chan struct{})
	forEachDone := make(chan struct{})
	go func() {
		defer close(forEachDone)
		tm.ForEach(func(mt *ManagedTarget) {
			close(inFn)
			mt.RLock()
			defer mt.RUnlock()
		})
	}()
	<-inFn
	within(t, 2*time.Second, "a tm.mu writer", func() {
		tm.mu.Lock()
		defer tm.mu.Unlock()
		tm.targets["t2"] = newManagedTarget("t2", retryTestConfig("t2", "127.0.0.1:1"))
	})
	within(t, 2*time.Second, "setTargetState", func() { tm.setTargetState("t1", collstore.StateRunning) })
	mt.Unlock()
	within(t, 2*time.Second, "ForEach", func() { <-forEachDone })
}

// A disabled target stays down when its connection settings change, and uses
// the new ones once it is enabled.
func TestApply_disabledTargetStaysDisabled(t *testing.T) {
	tm := newTargetsTestManager(t)
	oldAddr, newAddr := freeAddr(t), freeAddr(t)
	serveGNMI(t, oldAddr)
	serveGNMI(t, newAddr)

	tm.apply("t1", retryTestConfig("t1", oldAddr))
	waitForState(t, tm, "t1", collstore.StateRunning, time.Second)
	tm.SetIntendedState("t1", collstore.IntendedStateDisabled)

	cfg := retryTestConfig("t1", newAddr)
	cfg.Outputs = []string{"o2"}
	tm.apply("t1", cfg)
	ts := tm.GetTargetState("t1")
	if ts.State != collstore.StateStopped || ts.IntendedState != collstore.IntendedStateDisabled {
		t.Fatalf("after a config change: state %q, intended state %q", ts.State, ts.IntendedState)
	}

	tm.SetIntendedState("t1", collstore.IntendedStateEnabled)
	waitForState(t, tm, "t1", collstore.StateRunning, time.Second)
	if got := tm.Lookup("t1").T.Conn().Target(); got != newAddr {
		t.Fatalf("enabled target dials %q, want %q", got, newAddr)
	}
	if got := targetOutputs(tm, "t1"); !slices.Equal(got, []string{"o2"}) {
		t.Fatalf("outputs %v, want [o2]", got)
	}

	// Enabled again: a change reconnects it as usual.
	tm.apply("t1", retryTestConfig("t1", oldAddr))
	waitForState(t, tm, "t1", collstore.StateRunning, time.Second)
}

// A target that loses its cluster lock stops, then starts again once it can
// lock the key. It used to stay Failed for good.
func TestLockLost_targetRestarts(t *testing.T) {
	l := newLosableLocker()
	tm := startClusteredTargetsManager(t, l, time.Hour)
	addr := freeAddr(t)
	serveGNMI(t, addr)
	startAssignedTarget(t, tm, retryTestConfig("t1", addr))

	// Another member takes the lock: the target must wait for it.
	key := lockKey("t1")
	l.lose(key)
	l.hold(key, "node2")
	waitForState(t, tm, "t1", collstore.StateFailed, 2*time.Second)
	time.Sleep(300 * time.Millisecond)
	if st := tm.getTargetStateStr("t1"); st == collstore.StateRunning {
		t.Fatal("target runs while another member holds its lock")
	}
	if got := l.holder(key); got != "node2" {
		t.Fatalf("lock holder %q, want node2", got)
	}

	l.release(key)
	waitForState(t, tm, "t1", collstore.StateRunning, 5*time.Second)
	if got := l.holder(key); got != "node1" {
		t.Fatalf("restarted target's lock holder %q, want node1", got)
	}
	waitForNoRetry(t, tm.Lookup("t1"), time.Second)

	// and the new lock is watched as well
	l.lose(key)
	waitForState(t, tm, "t1", collstore.StateFailed, 2*time.Second)
	waitForState(t, tm, "t1", collstore.StateRunning, 5*time.Second)
}

// A retry after a start that failed with the lock held must end up Running
// with the lock: the lock goroutine of the failed start used to stop the new
// one and release its lock.
func TestRetry_keepsLockOfNewStart(t *testing.T) {
	l := newLosableLocker()
	l.keepDelay = 150 * time.Millisecond
	tm := startClusteredTargetsManager(t, l, time.Hour)
	const n = 3
	for i := range n {
		name, addr := fmt.Sprintf("t%02d", i), freeAddr(t)
		serveGNMIServer(t, addr, &failFirstCapsServer{})
		cfg := retryTestConfig(name, addr)
		cfg.RetryTimer = 20 * time.Millisecond
		if _, err := tm.store.Config.Set(context.Background(), "targets", name, cfg); err != nil {
			t.Fatal(err)
		}
		assignToSelf(t, tm, name)
	}
	assertAllRunningLocked(t, tm, l, n)
}

// Same for a target that reconnects because its connection settings changed.
func TestReconnect_keepsLockOfNewStart(t *testing.T) {
	l := newLosableLocker()
	l.keepDelay = 150 * time.Millisecond
	tm := startClusteredTargetsManager(t, l, time.Hour)
	const n = 3
	cfgs := make([]*types.TargetConfig, n)
	for i := range n {
		addr := freeAddr(t)
		serveGNMI(t, addr)
		cfgs[i] = retryTestConfig(fmt.Sprintf("t%02d", i), addr)
		startAssignedTarget(t, tm, cfgs[i])
	}
	const rounds = 2
	for round := range rounds {
		for _, cfg := range cfgs {
			c := cfg.DeepCopy()
			c.Timeout = time.Second + time.Duration(round+1)*time.Millisecond
			if _, err := tm.store.Config.Set(context.Background(), "targets", c.Name, c); err != nil {
				t.Fatal(err)
			}
		}
	}
	// wait for the last change to reach every target
	last := time.Second + rounds*time.Millisecond
	if !eventually(20*time.Second, func() bool {
		for _, cfg := range cfgs {
			mt := tm.Lookup(cfg.Name)
			mt.RLock()
			got := mt.T.Config.Timeout
			mt.RUnlock()
			if got != last {
				return false
			}
		}
		return true
	}) {
		t.Fatal("targets never got the last config")
	}
	assertAllRunningLocked(t, tm, l, n)
}

// assertAllRunningLocked waits until n targets run with their lock held, and
// checks that it stays that way.
func assertAllRunningLocked(t *testing.T, tm *TargetsManager, l *losableLocker, n int) {
	t.Helper()
	check := func() string {
		for i := range n {
			name := fmt.Sprintf("t%02d", i)
			if st := tm.getTargetStateStr(name); st != collstore.StateRunning {
				return fmt.Sprintf("%s is %q", name, st)
			}
			if h := l.holder(lockKey(name)); h != "node1" {
				return fmt.Sprintf("%s runs without its lock (holder %q)", name, h)
			}
		}
		return ""
	}
	var problem string
	if !eventually(5*time.Second, func() bool { problem = check(); return problem == "" }) {
		t.Fatal(problem)
	}
	time.Sleep(200 * time.Millisecond)
	if problem = check(); problem != "" {
		t.Fatalf("after settling: %s", problem)
	}
}

type failFirstCapsServer struct {
	capsOnlyServer
	mu    sync.Mutex
	calls int
}

func (s *failFirstCapsServer) Capabilities(ctx context.Context, req *gnmi.CapabilityRequest) (*gnmi.CapabilityResponse, error) {
	s.mu.Lock()
	s.calls++
	first := s.calls == 1
	s.mu.Unlock()
	if first {
		return nil, status.Error(codes.Unavailable, "booting")
	}
	return s.capsOnlyServer.Capabilities(ctx, req)
}

// A target whose lock another member holds when it is enabled is retried. It
// used to be left Stopped, a state the retry loop ends on.
func TestSetIntendedStateEnabled_retriesWhenLockIsHeld(t *testing.T) {
	l := newLosableLocker()
	tm := startClusteredTargetsManager(t, l, time.Hour)
	addr := freeAddr(t)
	serveGNMI(t, addr)
	cfg := retryTestConfig("t1", addr)
	cfg.Timeout = 200 * time.Millisecond
	startAssignedTarget(t, tm, cfg)
	tm.SetIntendedState("t1", collstore.IntendedStateDisabled)

	l.hold(lockKey("t1"), "node2")
	tm.SetIntendedState("t1", collstore.IntendedStateEnabled)
	if st := tm.getTargetStateStr("t1"); st != collstore.StateFailed {
		t.Fatalf("state %q while another member holds the lock, want %q", st, collstore.StateFailed)
	}
	l.release(lockKey("t1"))
	waitForState(t, tm, "t1", collstore.StateRunning, 5*time.Second)
}

// A reconnect that fails while a retry is pending must be retried too. The
// pending retry used to see the target Starting, and end.
func TestApply_reconnectWhileRetryPendingIsRetried(t *testing.T) {
	tm := newTargetsTestManager(t)
	refused, addr := freeAddr(t), freeAddr(t)
	cfg := retryTestConfig("t1", refused)
	cfg.RetryTimer = 100 * time.Millisecond
	tm.apply("t1", cfg)

	// This start fails after its 500ms timeout, during which the retry fires.
	srv := &hangingCapsServer{called: make(chan struct{}, 100)}
	stop := serveGNMIServer(t, addr, srv)
	cfg = retryTestConfig("t1", addr)
	cfg.Timeout = 500 * time.Millisecond
	tm.apply("t1", cfg)
	if st := tm.getTargetStateStr("t1"); st != collstore.StateFailed {
		t.Fatalf("state %q, want %q", st, collstore.StateFailed)
	}
	stop()
	serveGNMI(t, addr)
	waitForState(t, tm, "t1", collstore.StateRunning, 5*time.Second)
}
