package outputs_manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openconfig/gnmic/pkg/collector/managers/testutil"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/outputs"
)

type optionsOutput struct {
	outputs.Output
	options outputs.OutputOptions
}

func (o *optionsOutput) Init(_ context.Context, _ string, _ map[string]any, opts ...outputs.Option) error {
	for _, opt := range opts {
		if err := opt(&o.options); err != nil {
			return err
		}
	}
	return nil
}

// The proto settings in the global flags must reach the outputs.
func TestCreateOutputExtensionDecoder(t *testing.T) {
	dir := t.TempDir()
	def := "syntax = \"proto3\";\npackage test;\nmessage Info { string build_id = 1; }\n"
	if err := os.WriteFile(filepath.Join(dir, "ext.proto"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	st := testutil.NewTestStore(t)
	_, err := st.Config.Set(context.Background(), "global-flags", "global-flags", config.GlobalFlags{
		ProtoDir:             []string{dir},
		ProtoFile:            []string{"ext.proto"},
		RegisteredExtensions: []string{"999:test.Info"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewOutputsManager(context.Background(), st, nil, nil)
	out := new(optionsOutput)
	mgr.OutputsFactory = map[string]outputs.Initializer{"test": func() outputs.Output { return out }}
	mgr.createOutput("o1", map[string]any{"type": "test"})
	if out.options.ExtensionDecoder == nil {
		t.Fatal("extension decoder not passed to the output")
	}
}
