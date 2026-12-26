// SPDX-License-Identifier: Apache-2.0

package prometheus_output

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func TestPrometheus_WriteEventHonorsTimeout(t *testing.T) {
	p := initTestOutput(t, 1)
	defer p.Close()

	// Stop workers from draining by filling the buffer and then writing more
	// with a short timeout.
	cfg := map[string]any{
		"listen":      p.cfg.Load().Listen,
		"path":        "/metrics",
		"expiration":  "60s",
		"timeout":     "50ms",
		"num-workers": 4,
		"buffer-size": 1,
	}
	if err := p.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	ev := &formatters.EventMsg{Name: "m", Timestamp: 1, Values: map[string]any{"v": 1}}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			p.WriteEvent(context.Background(), ev)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("WriteEvent blocked on a full channel")
	}
}

func TestPrometheus_CloseAfterFailedListenUpdate(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	p := &prometheusOutput{}
	cfg := map[string]any{
		"listen":      "127.0.0.1:0",
		"path":        "/metrics",
		"expiration":  "60s",
		"timeout":     "1s",
		"num-workers": 1,
		"buffer-size": 8,
	}
	if err := p.Init(context.Background(), "prom-busy", cfg, outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))); err != nil {
		t.Fatal(err)
	}

	cfg["listen"] = busy.Addr().String()
	if err := p.Update(context.Background(), cfg); err == nil {
		t.Fatal("expected Update to fail on a busy listen address")
	}

	done := make(chan struct{})
	go func() {
		_ = p.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close blocked after a failed prometheus listen update")
	}
}

func TestPrometheus_UpdateKeepsServiceRegistrationIdentity(t *testing.T) {
	p := &prometheusOutput{}
	p.instanceName = "prom-out"
	cfg := &config{
		Name: "prom-out",
		ServiceRegistration: &serviceRegistration{
			Name: "prometheus-prom-out",
			Tags: []string{"env=test"},
		},
	}
	p.setName("prom-out", cfg)
	p.setClusterName("cluster-a", cfg)
	if cfg.ServiceRegistration.id != "prometheus-prom-out-prom-out" {
		t.Fatalf("id = %q", cfg.ServiceRegistration.id)
	}
	if len(cfg.ServiceRegistration.Tags) != 3 {
		t.Fatalf("tags = %v", cfg.ServiceRegistration.Tags)
	}
}
