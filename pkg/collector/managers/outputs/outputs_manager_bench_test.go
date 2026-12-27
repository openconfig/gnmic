package outputs_manager

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
)

// reconcileOutputs after a watch overflow, with every output already running
// its stored config: the common case, which must not restart anything.
func BenchmarkReconcileOutputsUnchanged(b *testing.B) {
	for _, n := range []int{50, 500} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			mgr, st, _, cancel := newOutputsTestManager(b)
			defer cancel()
			mgr.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			for i := range n {
				name := fmt.Sprintf("out%03d", i)
				cfg := map[string]any{"type": "mock", "topic": name, "batch-size": 100, "tags": []any{"a", "b"}}
				if _, err := st.Config.Set(context.Background(), "outputs", name, cfg); err != nil {
					b.Fatal(err)
				}
				mgr.createOutput(name, cfg)
			}
			for b.Loop() {
				mgr.reconcileOutputs()
			}
		})
	}
}
