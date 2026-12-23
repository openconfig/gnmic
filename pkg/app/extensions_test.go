package app

import (
	"os"
	"path/filepath"
	"testing"
)

// Proto files that only define extensions must not prevent subscribing.
func TestReadConfigsExtensionProtoFile(t *testing.T) {
	dir := t.TempDir()
	def := "syntax = \"proto3\";\npackage test;\nmessage Info { string build_id = 1; }\n"
	if err := os.WriteFile(filepath.Join(dir, "ext.proto"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	a := New()
	a.Config.ProtoDir = []string{dir}
	a.Config.ProtoFile = []string{"ext.proto"}
	if err := a.readConfigs(); err == nil {
		t.Fatal("expected an error without registered extensions")
	}
	a.Config.RegisteredExtensions = []string{"999:test.Info"}
	if err := a.readConfigs(); err != nil {
		t.Fatal(err)
	}
	if a.extDecoder == nil {
		t.Fatal("extension decoder not set")
	}
}
