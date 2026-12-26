// SPDX-License-Identifier: Apache-2.0

package jetstream_output

import (
	"context"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func TestJetstreamOutput_UpdatePreservesName(t *testing.T) {
	ns := startTestJetStreamServer(t)
	n := &jetstreamOutput{}
	cfg := map[string]any{
		"address":           ns.ClientURL(),
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       4,
		"connect-time-wait": "50ms",
		"num-workers":       1,
		"create-stream":     map[string]any{},
	}
	st := gomap.NewMemStore(store.StoreOptions[any]{})
	if err := n.Init(context.Background(), "stable-js", cfg, outputs.WithConfigStore(st)); err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if err := n.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := n.cfg.Load().Name; got != "stable-js" {
		t.Fatalf("name = %q, want stable-js", got)
	}
}

func TestJetstreamOutput_PublishHonorsWriteTimeout(t *testing.T) {
	n := &jetstreamOutput{}
	cfg := map[string]any{
		"address":           "127.0.0.1:1",
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       4,
		"connect-time-wait": "50ms",
		"num-workers":       1,
		"write-timeout":     "200ms",
		"create-stream":     map[string]any{},
	}
	st := gomap.NewMemStore(store.StoreOptions[any]{})
	if err := n.Init(context.Background(), "js-timeout", cfg, outputs.WithConfigStore(st)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = n.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked while JetStream could not connect")
	}
}
