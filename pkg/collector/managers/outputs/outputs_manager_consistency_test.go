package outputs_manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
	_ "github.com/openconfig/gnmic/pkg/outputs/file"
	"github.com/openconfig/gnmic/pkg/pipeline"
	zstore "github.com/zestor-dev/zestor/store"
)

// procOutput records the processor configs it receives, and can block in
// Update so a test can hold the event loop.
type procOutput struct {
	mockOutput
	pmu      sync.Mutex
	procs    map[string]map[string]any
	updating chan struct{}
	unblock  chan struct{}
}

func (p *procOutput) UpdateProcessor(name string, cfg map[string]any) error {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	if p.procs == nil {
		p.procs = map[string]map[string]any{}
	}
	p.procs[name] = cfg
	return nil
}

func (p *procOutput) proc(name string) map[string]any {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return p.procs[name]
}

func (p *procOutput) Update(ctx context.Context, cfg map[string]any) error {
	if p.updating != nil {
		p.updating <- struct{}{}
		<-p.unblock
	}
	return p.mockOutput.Update(ctx, cfg)
}

func startOutputs(t *testing.T, mgr *OutputsManager, cancel context.CancelFunc) {
	t.Helper()
	var wg sync.WaitGroup
	if err := mgr.Start(nil, &wg); err != nil {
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

func setOutput(t *testing.T, st *collstore.Store, name string, cfg map[string]any) {
	t.Helper()
	if _, err := st.Config.Set(context.Background(), "outputs", name, cfg); err != nil {
		t.Fatal(err)
	}
}

// The event loop may handle a delete after the output was configured again.
// It must not delete the new config.
func TestOutputsManager_deleteThenRecreateKeepsNewConfig(t *testing.T) {
	mgr, st, _, cancel := newOutputsTestManager(t)
	slow := &procOutput{updating: make(chan struct{}), unblock: make(chan struct{})}
	mgr.OutputsFactory["slow"] = func() outputs.Output { return slow }
	startOutputs(t, mgr, cancel)
	setOutput(t, st, "out1", map[string]any{"type": "mock", "v": 1})
	setOutput(t, st, "slow", map[string]any{"type": "slow", "v": 1})
	waitForOutputState(t, mgr, "out1", collstore.StateRunning)
	waitForOutputState(t, mgr, "slow", collstore.StateRunning)

	// Hold the loop so the delete and the create are both queued.
	setOutput(t, st, "slow", map[string]any{"type": "slow", "v": 2})
	<-slow.updating
	if _, _, err := st.Config.Delete(context.Background(), "outputs", "out1"); err != nil {
		t.Fatal(err)
	}
	setOutput(t, st, "out1", map[string]any{"type": "mock", "v": 2})
	// A marker written last tells when the loop has caught up.
	setOutput(t, st, "marker", map[string]any{"type": "mock"})
	close(slow.unblock)
	waitForOutputState(t, mgr, "marker", collstore.StateRunning)

	cfg, ok, err := st.Config.Get(context.Background(), "outputs", "out1")
	if err != nil || !ok {
		t.Fatalf("re-created config was deleted from the store (ok=%v err=%v)", ok, err)
	}
	if v := cfg.(map[string]any)["v"]; v != 2 {
		t.Fatalf("stored v = %v, want 2", v)
	}
	waitForOutputState(t, mgr, "out1", collstore.StateRunning)
}

// Processor updates lost to an overflow must reach the outputs that use the
// processor once the watch restarts.
func TestOutputsManager_processorsOverflowReappliesUpdates(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "2")
	mgr, st, _, cancel := newOutputsTestManager(t)
	out := &procOutput{updating: make(chan struct{}), unblock: make(chan struct{})}
	mgr.OutputsFactory["proc"] = func() outputs.Output { return out }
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
	startOutputs(t, mgr, cancel)
	setOutput(t, st, "out1", map[string]any{"type": "proc", "event-processors": names})
	waitForOutputState(t, mgr, "out1", collstore.StateRunning)

	setOutput(t, st, "out1", map[string]any{"type": "proc", "event-processors": names, "v": 2})
	<-out.updating
	for i := range n {
		if _, err := st.Config.Set(ctx, "processors", fmt.Sprintf("p%02d", i), map[string]any{"v": 1}); err != nil {
			t.Fatal(err)
		}
	}
	close(out.unblock)
	eventually(t, "every processor update to be applied", func() bool {
		for i := range n {
			if out.proc(fmt.Sprintf("p%02d", i))["v"] != 1 {
				return false
			}
		}
		return true
	})
}

func TestOutputsManager_updateProcessorReachesOutputs(t *testing.T) {
	mgr, st, _, cancel := newOutputsTestManager(t)
	out := &procOutput{}
	mgr.OutputsFactory["proc"] = func() outputs.Output { return out }
	startOutputs(t, mgr, cancel)
	ctx := context.Background()
	if _, err := st.Config.Set(ctx, "processors", "p1", map[string]any{"v": 0}); err != nil {
		t.Fatal(err)
	}
	setOutput(t, st, "out1", map[string]any{"type": "proc", "event-processors": []string{"p1"}})
	waitForOutputState(t, mgr, "out1", collstore.StateRunning)
	if _, err := st.Config.Set(ctx, "processors", "p1", map[string]any{"v": 1}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "processor update", func() bool { return out.proc("p1")["v"] == 1 })
}

func TestOutputsManager_processorsInUseFollowsConfig(t *testing.T) {
	mgr, _, _, cancel := newOutputsTestManager(t)
	defer cancel()
	mgr.createOutput("a", map[string]any{"type": "mock", "event-processors": []string{"p1", "p2"}})
	mgr.createOutput("b", map[string]any{"type": "mock", "event-processors": []string{"p2"}})
	mgr.updateOutput("a", map[string]any{"type": "mock", "event-processors": []string{"p3"}})
	check := func(want map[string]bool) {
		t.Helper()
		for p, w := range want {
			if got := mgr.ProcessorInUse(p); got != w {
				t.Errorf("ProcessorInUse(%s) = %v, want %v", p, got, w)
			}
		}
	}
	check(map[string]bool{"p1": false, "p2": true, "p3": true})
	if err := mgr.StopOutput("b"); err != nil {
		t.Fatal(err)
	}
	check(map[string]bool{"p2": false, "p3": true})
}

// Stop runs after the manager's context is cancelled at shutdown; the final
// states must still be recorded.
func TestOutputsManager_stopAfterCancelRecordsState(t *testing.T) {
	mgr, _, _, cancel := newOutputsTestManager(t)
	mgr.createOutput("ok", map[string]any{"type": "mock"})
	mgr.createOutput("bad", map[string]any{"type": "mock"})
	good, bad := runningOutput(t, mgr, "ok"), runningOutput(t, mgr, "bad")
	bad.closeErr = errors.New("close failed")
	cancel()
	mgr.Stop()
	if !good.isClosed() {
		t.Error("a failing output kept another one from being closed")
	}
	v, ok, _ := mgr.store.State.Get(context.Background(), collstore.KindOutputs, "ok")
	if !ok || v.(*collstore.OutputState).State != collstore.StateStopped {
		t.Errorf("state after Stop = %+v, want stopped", v)
	}
	if got := len(mgr.ListOutputStates()); got != 2 {
		t.Errorf("ListOutputStates returned %d states, want 2", got)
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

// The same with a real file output: an update to a path that cannot be opened
// must leave the first file receiving events.
func TestOutputsManager_fileOutputSurvivesRejectedUpdate(t *testing.T) {
	mgr, st, pipe, cancel := newOutputsTestManager(t)
	mgr.OutputsFactory["file"] = outputs.Outputs["file"]
	startOutputs(t, mgr, cancel)
	dir := t.TempDir()
	path := filepath.Join(dir, "out.txt")
	cfg := func(path string) map[string]any {
		return map[string]any{"type": "file", "filename": path, "format": "event"}
	}
	delivers := func(marker string) {
		t.Helper()
		pipe <- &pipeline.Msg{Events: []*formatters.EventMsg{{Name: marker, Values: map[string]any{"v": 1}}}}
		eventually(t, marker+" in the file", func() bool {
			b, _ := os.ReadFile(path)
			return strings.Contains(string(b), marker)
		})
	}
	setOutput(t, st, "f", cfg(path))
	waitForOutputState(t, mgr, "f", collstore.StateRunning)
	delivers("before-update")

	setOutput(t, st, "f", cfg(filepath.Join(dir, "missing", "out.txt")))
	eventually(t, "the update to be rejected", func() bool { return mgr.GetOutputState("f").FailedReason != "" })
	delivers("after-rejected-update")

	setOutput(t, st, "f", cfg(path))
	eventually(t, "the error to clear", func() bool { return mgr.GetOutputState("f").FailedReason == "" })
	delivers("after-restore")
}
