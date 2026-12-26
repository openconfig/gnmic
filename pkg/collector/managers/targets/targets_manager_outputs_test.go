package targets_manager

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/pipeline"
)

func targetOutputs(tm *TargetsManager, name string) []string {
	mt := tm.Lookup(name)
	mt.RLock()
	defer mt.RUnlock()
	return slices.Sorted(maps.Keys(mt.outputs))
}

// The outputs a running target sends to must match its config after every
// change. An empty set means all outputs.
func TestApply_outputsFollowConfig(t *testing.T) {
	type step struct {
		outputs []string
		newAddr bool
	}
	for name, steps := range map[string][]step{
		"list to list":                       {{outputs: []string{"o1"}}, {outputs: []string{"o2"}}},
		"all to list":                        {{}, {outputs: []string{"o1"}}},
		"list to all":                        {{outputs: []string{"o1"}}, {}},
		"list to all with reconnect":         {{outputs: []string{"o1"}}, {newAddr: true}},
		"all to list with reconnect":         {{}, {outputs: []string{"o1"}, newAddr: true}},
		"list to list with reconnect, again": {{outputs: []string{"o1"}}, {outputs: []string{"o2"}, newAddr: true}, {outputs: []string{"o3"}}},
	} {
		t.Run(name, func(t *testing.T) {
			tm := newTargetsTestManager(t)
			for _, o := range []string{"o1", "o2", "o3"} {
				if _, err := tm.store.Config.Set(context.Background(), "outputs", o, map[string]any{"type": "file"}); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { tm.remove("t1") })
			addr := freeAddr(t)
			serveGNMI(t, addr)
			for i, st := range steps {
				if st.newAddr {
					addr = freeAddr(t)
					serveGNMI(t, addr)
				}
				cfg := retryTestConfig("t1", addr)
				cfg.Outputs = st.outputs
				tm.apply("t1", cfg)
				if got := targetOutputs(tm, "t1"); !slices.Equal(got, st.outputs) {
					t.Fatalf("step %d: sends to %v, want %v", i, got, st.outputs)
				}
				if s := tm.getTargetStateStr("t1"); s != collstore.StateRunning {
					t.Fatalf("step %d: state %q, want running", i, s)
				}
			}
		})
	}
}

// Updates received after a reconnect must carry the outputs that came with
// the new address.
func TestApply_reconnectSendsToNewOutputs(t *testing.T) {
	tm := newTargetsTestManager(t)
	pipe := make(chan *pipeline.Msg, 8)
	tm.out = pipe
	sub := streamSubscription("sub1", "/a")
	if _, err := tm.store.Config.Set(context.Background(), "subscriptions", sub.Name, sub); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tm.remove("t1") })

	apply := func(outputs ...string) {
		t.Helper()
		addr := freeAddr(t)
		serveStreamGNMI(t, addr, newStreamServer())
		cfg := retryTestConfig("t1", addr)
		cfg.Subscriptions = []string{sub.Name}
		cfg.Outputs = outputs
		tm.apply("t1", cfg)
		// Each connection sends one update and one sync response.
		for range 2 {
			select {
			case msg := <-pipe:
				if got := slices.Sorted(maps.Keys(msg.Outputs)); !slices.Equal(got, outputs) {
					t.Fatalf("update sent to %v, want %v", got, outputs)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no update received")
			}
		}
	}
	apply("o1")
	apply("o2")
	apply()
}

// The set of outputs is the target's own: changing it must not write into the
// stored config.
func TestApply_outputsDoNotMutateStoredConfig(t *testing.T) {
	tm := newTargetsTestManager(t)
	t.Cleanup(func() { tm.remove("t1") })
	addr := freeAddr(t)
	serveGNMI(t, addr)
	var stored []*types.TargetConfig
	for _, outs := range [][]string{{"o1"}, {"o2", "o3"}, nil} {
		cfg := retryTestConfig("t1", addr)
		cfg.Outputs = outs
		stored = append(stored, cfg)
		tm.apply("t1", cfg)
	}
	for i, want := range [][]string{{"o1"}, {"o2", "o3"}, nil} {
		if !slices.Equal(stored[i].Outputs, want) {
			t.Errorf("config %d outputs = %v, want %v", i, stored[i].Outputs, want)
		}
	}
}
