package inputs_manager

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/inputs"
	"github.com/openconfig/gnmic/pkg/pipeline"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

// mockInput is written by the manager goroutine and read by tests, so every
// field is guarded by mu; tests read it through snapshot.
type mockInput struct {
	mu          sync.Mutex
	name        string
	startCount  int
	updateCount int
	closed      bool
	updateErr   error
	closeErr    error
}

func (m *mockInput) snapshot() (startCount, updateCount int, closed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startCount, m.updateCount, m.closed
}

func (m *mockInput) starts() int    { s, _, _ := m.snapshot(); return s }
func (m *mockInput) isClosed() bool { _, _, c := m.snapshot(); return c }

func (m *mockInput) Start(_ context.Context, name string, _ map[string]any, _ ...inputs.Option) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.name = name
	m.startCount++
	return nil
}

func (m *mockInput) Validate(map[string]any) error { return nil }

func (m *mockInput) Update(map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.updateErr != nil {
		return m.updateErr
	}
	m.updateCount++
	return nil
}

func (m *mockInput) UpdateProcessor(string, map[string]any) error { return nil }

func (m *mockInput) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closeErr != nil {
		return m.closeErr
	}
	m.closed = true
	return nil
}

func newInputsTestManager(t *testing.T) (*InputsManager, *collstore.Store, context.CancelFunc) {
	t.Helper()
	cfgStore := gomap.NewMemStore[any](store.StoreOptions[any]{})
	st := collstore.NewStore(cfgStore)
	t.Cleanup(func() { _ = cfgStore.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	pipe := make(chan *pipeline.Msg, 8)
	mgr := NewInputsManager(ctx, st, pipe)
	mgr.logger = slog.Default()
	mgr.inputFactories = map[string]inputs.Initializer{
		"mock": func() inputs.Input { return &mockInput{} },
	}
	return mgr, st, cancel
}

func waitForInputState(t *testing.T, mgr *InputsManager, name, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st := mgr.GetInputState(name); st != nil && st.State == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := ""
	if st := mgr.GetInputState(name); st != nil {
		got = st.State
	}
	t.Fatalf("input %q state = %q, want %q", name, got, want)
}

func TestInputsManager_createAndDeleteViaStore(t *testing.T) {
	mgr, st, cancel := newInputsTestManager(t)
	defer cancel()

	var wg sync.WaitGroup
	if err := mgr.Start(&wg); err != nil {
		t.Fatalf("Start: %v", err)
	}

	cfg := map[string]any{"type": "mock"}
	if _, err := st.Config.Set(context.Background(), "inputs", "in1", cfg); err != nil {
		t.Fatalf("set input: %v", err)
	}
	waitForInputState(t, mgr, "in1", collstore.StateRunning)

	mgr.mu.RLock()
	mi, ok := mgr.inputs["in1"]
	mgr.mu.RUnlock()
	if !ok {
		t.Fatal("input not registered")
	}
	mi.RLock()
	impl := mi.Impl.(*mockInput)
	mi.RUnlock()
	if impl.starts() != 1 {
		t.Fatalf("startCount = %d, want 1", impl.starts())
	}

	if _, _, err := st.Config.Delete(context.Background(), "inputs", "in1"); err != nil {
		t.Fatalf("delete input config: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.RLock()
		_, ok := mgr.inputs["in1"]
		mgr.mu.RUnlock()
		if !ok && impl.isClosed() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !impl.isClosed() {
		t.Fatal("expected input closed")
	}
	mgr.mu.RLock()
	_, stillThere := mgr.inputs["in1"]
	mgr.mu.RUnlock()
	if stillThere {
		t.Fatal("expected input removed from manager")
	}
}

func TestInputsManager_updateBeforeCreateDoesNotDeadlock(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()

	done := make(chan struct{})
	go func() {
		mgr.updateInput("in1", map[string]any{"type": "mock"})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("updateInput blocked (deadlock?)")
	}

	waitForInputState(t, mgr, "in1", collstore.StateRunning)
}

func TestInputsManager_updateExistingInput(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()

	mgr.createInput("in1", map[string]any{"type": "mock"})
	waitForInputState(t, mgr, "in1", collstore.StateRunning)

	mgr.updateInput("in1", map[string]any{"type": "mock", "topic": "telemetry"})
	mgr.mu.RLock()
	impl := mgr.inputs["in1"].Impl.(*mockInput)
	mgr.mu.RUnlock()
	if _, updates, _ := impl.snapshot(); updates != 1 {
		t.Fatalf("updateCount = %d, want 1", updates)
	}
}

func TestInputsManager_createExistingInputUpdates(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()

	mgr.createInput("in1", map[string]any{"type": "mock"})
	waitForInputState(t, mgr, "in1", collstore.StateRunning)

	mgr.mu.RLock()
	first := mgr.inputs["in1"].Impl.(*mockInput)
	mgr.mu.RUnlock()

	mgr.createInput("in1", map[string]any{"type": "mock", "topic": "telemetry"})

	mgr.mu.RLock()
	got := mgr.inputs["in1"].Impl.(*mockInput)
	mgr.mu.RUnlock()
	if got != first {
		t.Fatal("create replaced a running input")
	}
	starts, updates, closed := first.snapshot()
	if closed {
		t.Fatal("running input was closed")
	}
	if starts != 1 {
		t.Fatalf("startCount = %d, want 1", starts)
	}
	if updates != 1 {
		t.Fatalf("updateCount = %d, want 1", updates)
	}
}

type blockingStartInput struct {
	mockInput
	started chan struct{}
	unblock chan struct{}
}

func (m *blockingStartInput) Start(ctx context.Context, name string, cfg map[string]any, opts ...inputs.Option) error {
	select {
	case <-m.started:
	default:
		close(m.started)
	}
	<-m.unblock
	return m.mockInput.Start(ctx, name, cfg, opts...)
}

// Changes made while the manager is busy exceed the watch buffer and are merged.
// The running inputs must still end up matching the store.
func TestInputsManager_slowWatchUpdatesRunningInputs(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "8")

	mgr, st, cancel := newInputsTestManager(t)
	defer cancel()

	created := make([]*mockInput, 0)
	var createdMu sync.Mutex
	blocker := &blockingStartInput{
		started: make(chan struct{}),
		unblock: make(chan struct{}),
	}
	mgr.inputFactories = map[string]inputs.Initializer{
		"mock": func() inputs.Input {
			m := &mockInput{}
			createdMu.Lock()
			created = append(created, m)
			createdMu.Unlock()
			return m
		},
		"block": func() inputs.Input { return blocker },
	}

	var wg sync.WaitGroup
	if err := mgr.Start(&wg); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if _, err := st.Config.Set(context.Background(), "inputs", "keep", map[string]any{"type": "mock"}); err != nil {
		t.Fatalf("set keep: %v", err)
	}
	if _, err := st.Config.Set(context.Background(), "inputs", "gone", map[string]any{"type": "mock"}); err != nil {
		t.Fatalf("set gone: %v", err)
	}
	waitForInputState(t, mgr, "keep", collstore.StateRunning)
	waitForInputState(t, mgr, "gone", collstore.StateRunning)

	mgr.mu.RLock()
	keep := mgr.inputs["keep"].Impl.(*mockInput)
	gone := mgr.inputs["gone"].Impl.(*mockInput)
	mgr.mu.RUnlock()

	if _, err := st.Config.Set(context.Background(), "inputs", "blocker", map[string]any{"type": "block"}); err != nil {
		t.Fatalf("set blocker: %v", err)
	}
	select {
	case <-blocker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("blocker input did not start")
	}

	if _, err := st.Config.Set(context.Background(), "inputs", "keep", map[string]any{"type": "mock", "topic": "updated"}); err != nil {
		t.Fatalf("update keep: %v", err)
	}
	if _, _, err := st.Config.Delete(context.Background(), "inputs", "gone"); err != nil {
		t.Fatalf("delete gone: %v", err)
	}
	if _, err := st.Config.Set(context.Background(), "inputs", "new", map[string]any{"type": "mock"}); err != nil {
		t.Fatalf("set new: %v", err)
	}
	for i := 0; i < 20; i++ {
		if _, err := st.Config.Set(context.Background(), "inputs", "keep", map[string]any{"type": "mock", "n": i}); err != nil {
			t.Fatalf("flood keep: %v", err)
		}
	}

	close(blocker.unblock)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.RLock()
		keepMI, keepOK := mgr.inputs["keep"]
		_, goneOK := mgr.inputs["gone"]
		_, newOK := mgr.inputs["new"]
		mgr.mu.RUnlock()
		keepStarts, keepUpdates, keepClosed := keep.snapshot()
		_, _, goneClosed := gone.snapshot()
		if keepOK && !goneOK && newOK && !keepClosed && goneClosed && keepMI.Impl == keep && keepUpdates > 0 {
			createdMu.Lock()
			n := len(created)
			createdMu.Unlock()
			if n != 3 { // keep, gone, new
				t.Fatalf("created inputs = %d, want 3", n)
			}
			if keepStarts != 1 {
				t.Fatalf("keep startCount = %d, want 1", keepStarts)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mgr.mu.RLock()
	_, keepOK := mgr.inputs["keep"]
	_, goneOK := mgr.inputs["gone"]
	_, newOK := mgr.inputs["new"]
	mgr.mu.RUnlock()
	_, keepUpdates, keepClosed := keep.snapshot()
	_, _, goneClosed := gone.snapshot()
	t.Fatalf("merged changes not applied: keep=%v gone=%v new=%v keepClosed=%v goneClosed=%v updates=%d",
		keepOK, goneOK, newOK, keepClosed, goneClosed, keepUpdates)
}

func TestInputsManager_processorInUse(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()

	mgr.createInput("in1", map[string]any{
		"type":             "mock",
		"event-processors": []string{"proc1"},
	})
	if !mgr.ProcessorInUse("proc1") {
		t.Fatal("expected proc1 in use")
	}
}

func runningInput(t *testing.T, mgr *InputsManager, name string) *mockInput {
	t.Helper()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	mi, ok := mgr.inputs[name]
	if !ok {
		t.Fatalf("input %q is not running", name)
	}
	return mi.Impl.(*mockInput)
}

// Reconcile reports every configured input. One already running with the same
// config must not be updated, or every reconcile restarts every input.
func TestInputsManager_createSameConfigSkipsUpdate(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()

	mgr.createInput("in1", map[string]any{"type": "mock", "topic": "t"})
	mgr.createInput("in1", map[string]any{"type": "mock", "topic": "t"})

	if starts, updates, _ := runningInput(t, mgr, "in1").snapshot(); starts != 1 || updates != 0 {
		t.Fatalf("starts=%d updates=%d, want 1 and 0", starts, updates)
	}
}

// An implementation cannot take another type's config: a type change must
// replace the input instead of calling Update on the old one.
func TestInputsManager_typeChangeRecreatesInput(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()
	mgr.inputFactories["other"] = func() inputs.Input { return &mockInput{} }

	mgr.createInput("in1", map[string]any{"type": "mock"})
	old := runningInput(t, mgr, "in1")

	mgr.createInput("in1", map[string]any{"type": "other"})

	_, oldUpdates, oldClosed := old.snapshot()
	if !oldClosed || oldUpdates != 0 {
		t.Fatalf("old input closed=%v updates=%d, want closed and never updated", oldClosed, oldUpdates)
	}
	if runningInput(t, mgr, "in1") == old {
		t.Fatal("type change kept the old implementation")
	}
	waitForInputState(t, mgr, "in1", collstore.StateRunning)
}

// A failed Update leaves the input running on its previous config: it must stay
// running, with the reason visible, and the reason must go away once the input
// matches its stored config again.
func TestInputsManager_updateFailureKeepsRunning(t *testing.T) {
	good := map[string]any{"type": "mock", "v": 1}
	for name, recovered := range map[string]map[string]any{
		"previous config restored": {"type": "mock", "v": 1},
		"new valid config":         {"type": "mock", "v": 3},
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _, cancel := newInputsTestManager(t)
			defer cancel()
			mgr.createInput("in1", good)
			impl := runningInput(t, mgr, "in1")
			setUpdateErr := func(err error) {
				impl.mu.Lock()
				defer impl.mu.Unlock()
				impl.updateErr = err
			}
			check := func(step string, wantReason bool) {
				t.Helper()
				if runningInput(t, mgr, "in1") != impl {
					t.Fatalf("%s: input was replaced", step)
				}
				st := mgr.GetInputState("in1")
				if st.State != collstore.StateRunning || (st.FailedReason != "") != wantReason {
					t.Errorf("%s: state %q reason %q, want running with reason: %v", step, st.State, st.FailedReason, wantReason)
				}
			}

			setUpdateErr(errors.New("rejected"))
			mgr.updateInput("in1", map[string]any{"type": "mock", "v": 2})
			check("after the failed update", true)
			setUpdateErr(nil)
			mgr.updateInput("in1", recovered)
			check("after recovery", false)
		})
	}
}

// An update must not hide that an input failed to close.
func TestInputsManager_restoredConfigKeepsCloseFailure(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()
	cfg := map[string]any{"type": "mock"}
	mgr.createInput("in1", cfg)
	impl := runningInput(t, mgr, "in1")
	impl.mu.Lock()
	impl.closeErr = errors.New("close failed")
	impl.mu.Unlock()
	if err := mgr.DeleteInput("in1"); err == nil {
		t.Fatal("no error from a failed close")
	}
	mgr.updateInput("in1", cfg)
	if st := mgr.GetInputState("in1"); st == nil || st.State != collstore.StateFailed {
		t.Fatalf("state = %+v, want failed", st)
	}
}

// An input reconcile cannot stop is still running, so its state must stay
// visible instead of being deleted.
func TestInputsManager_reconcileStopFailureKeepsState(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()

	mgr.createInput("stuck", map[string]any{"type": "mock"})
	impl := runningInput(t, mgr, "stuck")
	impl.mu.Lock()
	impl.closeErr = errors.New("close failed")
	impl.mu.Unlock()

	mgr.reconcileInputs() // "stuck" is not in the store

	runningInput(t, mgr, "stuck")
	waitForInputState(t, mgr, "stuck", collstore.StateFailed)
}

// An input that failed to start is never in mgr.inputs. If it is deleted while
// the watch is down, reconcile must still drop its state.
func TestInputsManager_reconcileDropsStaleFailedState(t *testing.T) {
	mgr, st, cancel := newInputsTestManager(t)
	defer cancel()

	mgr.createInput("bad", map[string]any{"type": "unknown"})
	waitForInputState(t, mgr, "bad", collstore.StateFailed)
	if _, err := st.Config.Set(context.Background(), "inputs", "kept-bad", map[string]any{"type": "unknown"}); err != nil {
		t.Fatal(err)
	}
	mgr.createInput("kept-bad", map[string]any{"type": "unknown"})

	mgr.reconcileInputs() // "bad" is not in the store, "kept-bad" is

	if st := mgr.GetInputState("bad"); st != nil {
		t.Fatalf("state of deleted input left behind: %+v", st)
	}
	waitForInputState(t, mgr, "kept-bad", collstore.StateFailed)
}
