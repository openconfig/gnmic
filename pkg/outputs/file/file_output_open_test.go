// SPDX-License-Identifier: Apache-2.0

package file

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/outputs"
)

func TestFile_InitHonorsCancelWhenOpenFails(t *testing.T) {
	f := &File{}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := f.Init(ctx, "file-cancel", map[string]any{
		"filename":  filepath.Join(t.TempDir(), "missing", "out.json"),
		"file-type": "file",
	}, outputs.WithConfigStore(newStore()))
	if err == nil {
		_ = f.Close()
		t.Fatal("expected Init to fail when the file cannot be opened")
	}
}

func TestFile_UpdateReturnsOpenError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	f := &File{}
	if err := f.Init(context.Background(), "file-update", map[string]any{
		"filename":  path,
		"file-type": "file",
	}, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	done := make(chan error, 1)
	go func() {
		done <- f.Update(context.Background(), map[string]any{
			"filename":  filepath.Join(dir, "missing", "out.json"),
			"file-type": "file",
		})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected Update to return the open error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Update blocked retrying a failed file open")
	}
}
