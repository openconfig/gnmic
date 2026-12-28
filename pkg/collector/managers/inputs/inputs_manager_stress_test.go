package inputs_manager

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"sync"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/inputs"
)

// With a watch buffer of 1, concurrent writers keep the inputs watch behind, so
// it merges changes. Once they stop, the running inputs must match the store exactly
// (names, configs, types) and every running input must be in state Running.
func TestInputsManager_slowWatchStressConverges(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test")
	}
	t.Setenv(collstore.WatchBufferSizeEnv, "1")
	mgr, st, cancel := newInputsTestManager(t)
	defer cancel()
	mgr.inputFactories = map[string]inputs.Initializer{
		"mock":  func() inputs.Input { return &mockInput{} },
		"mock2": func() inputs.Input { return &mockInput{} },
	}
	var wg sync.WaitGroup
	if err := mgr.Start(&wg); err != nil {
		t.Fatal(err)
	}

	const names, writers, ops = 24, 4, 1500
	// Each writer owns its names, so the last write to every name is known and
	// the test can tell whether the manager lost or altered a stored config.
	written := make([]map[string]any, writers)
	var ww sync.WaitGroup
	for w := range writers {
		ww.Add(1)
		go func() {
			defer ww.Done()
			last := map[string]any{}
			written[w] = last
			r := rand.New(rand.NewPCG(uint64(w), 1))
			ctx := context.Background()
			for range ops {
				name := fmt.Sprintf("in%02d", r.IntN(names/writers)*writers+w)
				if r.IntN(4) == 0 {
					_, _, _ = st.Config.Delete(ctx, "inputs", name)
					delete(last, name)
					continue
				}
				typ := "mock"
				if r.IntN(3) == 0 {
					typ = "mock2"
				}
				cfg := map[string]any{"type": typ, "v": r.IntN(5)}
				_, _ = st.Config.Set(ctx, "inputs", name, cfg)
				last[name] = cfg
			}
		}()
	}
	ww.Wait()
	expected := map[string]any{}
	for _, last := range written {
		maps.Copy(expected, last)
	}

	diff := func() string {
		want, err := st.Config.List(context.Background(), "inputs")
		if err != nil {
			return err.Error()
		}
		if !reflect.DeepEqual(want, expected) {
			return fmt.Sprintf("store holds %d configs that differ from the %d written", len(want), len(expected))
		}
		mgr.mu.RLock()
		defer mgr.mu.RUnlock()
		if len(mgr.inputs) != len(want) {
			return fmt.Sprintf("%d inputs running, %d configured", len(mgr.inputs), len(want))
		}
		for name, cfg := range want {
			mi, ok := mgr.inputs[name]
			if !ok {
				return name + " not running"
			}
			if !reflect.DeepEqual(mi.Cfg, cfg) {
				return fmt.Sprintf("%s runs %v, stored %v", name, mi.Cfg, cfg)
			}
		}
		for name := range want {
			if s := mgr.GetInputState(name); s == nil || s.State != collstore.StateRunning {
				return fmt.Sprintf("%s state %+v", name, s)
			}
		}
		keys, _ := st.State.Keys(context.Background(), collstore.KindInputs)
		for _, k := range keys {
			if _, ok := want[k]; !ok {
				return "stale state for " + k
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
