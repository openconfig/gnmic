package inputs_manager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/inputs"
	zstore "github.com/zestor-dev/zestor/store"
)

// procInput records the processor configs it receives, and can block in
// Update so a test can hold the event loop.
type procInput struct {
	mockInput
	pmu      sync.Mutex
	procs    map[string]map[string]any
	updating chan struct{}
	unblock  chan struct{}
}

func (p *procInput) UpdateProcessor(name string, cfg map[string]any) error {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	if p.procs == nil {
		p.procs = map[string]map[string]any{}
	}
	p.procs[name] = cfg
	return nil
}

func (p *procInput) proc(name string) map[string]any {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return p.procs[name]
}

func (p *procInput) Update(cfg map[string]any) error {
	if p.updating != nil {
		p.updating <- struct{}{}
		<-p.unblock
	}
	return p.mockInput.Update(cfg)
}

func startInputs(t *testing.T, mgr *InputsManager, cancel context.CancelFunc) {
	t.Helper()
	var wg sync.WaitGroup
	if err := mgr.Start(&wg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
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

func setInput(t *testing.T, st *collstore.Store, name string, cfg map[string]any) {
	t.Helper()
	if _, err := st.Config.Set(context.Background(), "inputs", name, cfg); err != nil {
		t.Fatal(err)
	}
}

// The event loop may handle a delete after the input was configured again.
// It must not delete the new config.
func TestInputsManager_deleteThenRecreateKeepsNewConfig(t *testing.T) {
	mgr, st, cancel := newInputsTestManager(t)
	slow := &procInput{updating: make(chan struct{}), unblock: make(chan struct{})}
	mgr.inputFactories["slow"] = func() inputs.Input { return slow }
	startInputs(t, mgr, cancel)
	setInput(t, st, "in1", map[string]any{"type": "mock", "v": 1})
	setInput(t, st, "slow", map[string]any{"type": "slow", "v": 1})
	waitForInputState(t, mgr, "in1", collstore.StateRunning)
	waitForInputState(t, mgr, "slow", collstore.StateRunning)

	// Hold the loop so the delete and the create are both queued.
	setInput(t, st, "slow", map[string]any{"type": "slow", "v": 2})
	<-slow.updating
	if _, _, err := st.Config.Delete(context.Background(), "inputs", "in1"); err != nil {
		t.Fatal(err)
	}
	setInput(t, st, "in1", map[string]any{"type": "mock", "v": 2})
	// A marker written last tells when the loop has caught up.
	setInput(t, st, "marker", map[string]any{"type": "mock"})
	close(slow.unblock)
	waitForInputState(t, mgr, "marker", collstore.StateRunning)

	cfg, ok, err := st.Config.Get(context.Background(), "inputs", "in1")
	if err != nil || !ok {
		t.Fatalf("re-created config was deleted from the store (ok=%v err=%v)", ok, err)
	}
	if v := cfg.(map[string]any)["v"]; v != 2 {
		t.Fatalf("stored v = %v, want 2", v)
	}
	waitForInputState(t, mgr, "in1", collstore.StateRunning)
}

// Processor updates lost to an overflow must reach the inputs that use the
// processor once the watch restarts.
func TestInputsManager_processorsOverflowReappliesUpdates(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "2")
	mgr, st, cancel := newInputsTestManager(t)
	in := &procInput{updating: make(chan struct{}), unblock: make(chan struct{})}
	mgr.inputFactories["proc"] = func() inputs.Input { return in }
	ctx := context.Background()
	const n = 20
	names := make([]any, n)
	for i := range n {
		name := fmt.Sprintf("p%02d", i)
		names[i] = name
		if _, err := st.Config.Set(ctx, "processors", name, map[string]any{"v": 0}); err != nil {
			t.Fatal(err)
		}
	}
	startInputs(t, mgr, cancel)
	setInput(t, st, "in1", map[string]any{"type": "proc", "event-processors": names})
	waitForInputState(t, mgr, "in1", collstore.StateRunning)

	setInput(t, st, "in1", map[string]any{"type": "proc", "event-processors": names, "v": 2})
	<-in.updating
	for i := range n {
		if _, err := st.Config.Set(ctx, "processors", fmt.Sprintf("p%02d", i), map[string]any{"v": 1}); err != nil {
			t.Fatal(err)
		}
	}
	close(in.unblock)
	eventually(t, "every processor update to be applied", func() bool {
		for i := range n {
			if in.proc(fmt.Sprintf("p%02d", i))["v"] != 1 {
				return false
			}
		}
		return true
	})
}

func TestInputsManager_updateProcessorReachesInputs(t *testing.T) {
	mgr, st, cancel := newInputsTestManager(t)
	in := &procInput{}
	mgr.inputFactories["proc"] = func() inputs.Input { return in }
	startInputs(t, mgr, cancel)
	ctx := context.Background()
	if _, err := st.Config.Set(ctx, "processors", "p1", map[string]any{"v": 0}); err != nil {
		t.Fatal(err)
	}
	setInput(t, st, "in1", map[string]any{"type": "proc", "event-processors": []string{"p1"}})
	waitForInputState(t, mgr, "in1", collstore.StateRunning)
	if _, err := st.Config.Set(ctx, "processors", "p1", map[string]any{"v": 1}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "processor update", func() bool { return in.proc("p1")["v"] == 1 })
}

func TestInputsManager_processorsInUseFollowsConfig(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	defer cancel()
	mgr.createInput("a", map[string]any{"type": "mock", "event-processors": []string{"p1", "p2"}})
	mgr.createInput("b", map[string]any{"type": "mock", "event-processors": []string{"p2"}})
	mgr.updateInput("a", map[string]any{"type": "mock", "event-processors": []string{"p3"}})
	check := func(want map[string]bool) {
		t.Helper()
		for p, w := range want {
			if got := mgr.ProcessorInUse(p); got != w {
				t.Errorf("ProcessorInUse(%s) = %v, want %v", p, got, w)
			}
		}
	}
	check(map[string]bool{"p1": false, "p2": true, "p3": true})
	if err := mgr.stopInput("b"); err != nil {
		t.Fatal(err)
	}
	check(map[string]bool{"p2": false, "p3": true})
}

// Stop runs after the manager's context is cancelled at shutdown; the final
// states must still be recorded.
func TestInputsManager_stopAfterCancelRecordsState(t *testing.T) {
	mgr, _, cancel := newInputsTestManager(t)
	mgr.createInput("ok", map[string]any{"type": "mock"})
	mgr.createInput("bad", map[string]any{"type": "mock"})
	good, bad := runningInput(t, mgr, "ok"), runningInput(t, mgr, "bad")
	bad.closeErr = errors.New("close failed")
	cancel()
	mgr.Stop()
	if !good.isClosed() {
		t.Error("a failing output kept another one from being closed")
	}
	v, ok, _ := mgr.store.State.Get(context.Background(), collstore.KindInputs, "ok")
	if !ok || v.(*collstore.InputState).State != collstore.StateStopped {
		t.Errorf("state after Stop = %+v, want stopped", v)
	}
	if got := len(mgr.ListInputStates()); got != 2 {
		t.Errorf("ListInputStates returned %d states, want 2", got)
	}
}

func TestWatchEventErr(t *testing.T) {
	if err := watchEventErr(nil, false); !errors.Is(err, zstore.ErrClosed) {
		t.Errorf("closed channel: %v", err)
	}
	if err := watchEventErr(&zstore.Event[any]{Err: zstore.ErrDecode}, true); !errors.Is(err, zstore.ErrDecode) {
		t.Errorf("event error: %v", err)
	}
	if err := watchEventErr(&zstore.Event[any]{}, true); !errors.Is(err, zstore.ErrWatchOverflow) {
		t.Errorf("no detail: %v", err)
	}
}
