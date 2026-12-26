// SPDX-License-Identifier: Apache-2.0

package file

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func TestFile_FailedUpdateKeepsOldFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	f := &File{}
	if err := f.Init(context.Background(), "file-keep", map[string]any{
		"filename":  path,
		"file-type": "file",
		"format":    "json",
	}, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if err := f.Update(context.Background(), map[string]any{
		"filename":  filepath.Join(dir, "missing", "out.json"),
		"file-type": "file",
		"format":    "event",
	}); err == nil {
		t.Fatal("expected Update to fail")
	}
	if got := f.dynCfg.Load().mo.Format; got != "json" {
		t.Fatalf("format = %q, want json after failed Update", got)
	}

	f.Write(context.Background(), &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1,
				Prefix:    &gnmi.Path{Target: "r1"},
				Update: []*gnmi.Update{{
					Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "system"}}},
					Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: "ok"}},
				}},
			},
		},
	}, outputs.Meta{"source": "r1", "subscription-name": "sub1"})
}
