package file

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmi/proto/gnmi_ext"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"

	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
)

// The decoder must be used after Init and still be there after Update.
func TestFileOutputDecodesRegisteredExtensions(t *testing.T) {
	dir := t.TempDir()
	def := "syntax = \"proto3\";\npackage test;\nmessage Info { string build_id = 1; }\n"
	if err := os.WriteFile(filepath.Join(dir, "ext.proto"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	decoder, err := formatters.NewExtensionDecoder([]string{dir}, []string{"ext.proto"}, []string{"999:test.Info"})
	if err != nil {
		t.Fatal(err)
	}
	st := gomap.NewMemStore[any](store.StoreOptions[any]{})
	defer st.Close()
	filename := filepath.Join(dir, "out.json")
	cfg := map[string]any{"filename": filename, "format": "event"}
	f := outputs.Outputs["file"]()
	if err := f.Init(context.Background(), "f1", cfg, outputs.WithConfigStore(st), outputs.WithExtensionDecoder(decoder)); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rsp := &gnmi.SubscribeResponse{Extension: []*gnmi_ext.Extension{{
		Ext: &gnmi_ext.Extension_RegisteredExt{
			RegisteredExt: &gnmi_ext.RegisteredExtension{Id: 999, Msg: []byte("\x0a\x02b7")},
		},
	}}}
	f.Write(context.Background(), rsp, outputs.Meta{"source": "r1"})
	if err := f.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	f.Write(context.Background(), rsp, outputs.Meta{"source": "r1"})
	b, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"msg":{"build_id":"b7"}`); n != 2 {
		t.Fatalf("got %d decoded extensions, want 2: %s", n, b)
	}
}
