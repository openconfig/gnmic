// SPDX-License-Identifier: Apache-2.0

package prometheus_output

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func TestPrometheus_SamePortListenRewrite(t *testing.T) {
	p := &prometheusOutput{}
	cfg := map[string]any{
		"listen":      "127.0.0.1:0",
		"path":        "/metrics",
		"expiration":  "60s",
		"timeout":     "1s",
		"num-workers": 1,
		"buffer-size": 8,
	}
	if err := p.Init(context.Background(), "prom-port", cfg, outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))); err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	p.Lock()
	listener := p.listener
	p.Unlock()
	if listener == nil {
		t.Fatal("prometheus listener was not stored")
	}
	port := listener.Addr().(*net.TCPAddr).Port

	cfg["listen"] = ":" + itoa(port)
	if err := p.Update(context.Background(), cfg); err != nil {
		t.Fatalf("same-port listen rewrite failed: %v", err)
	}

	cfg["listen"] = "127.0.0.1:" + itoa(port)
	if err := p.Update(context.Background(), cfg); err != nil {
		t.Fatalf("same-port listen rewrite back to host:port failed: %v", err)
	}
}

func TestPrometheus_UpdateDoesNotHangOnSilentConsul(t *testing.T) {
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
		}
	}))
	defer silent.Close()
	defer silent.CloseClientConnections()

	p := &prometheusOutput{}
	cfg := map[string]any{
		"listen":      "127.0.0.1:0",
		"path":        "/metrics",
		"expiration":  "60s",
		"timeout":     "1s",
		"num-workers": 1,
		"buffer-size": 8,
		"service-registration": map[string]any{
			"address": silent.Listener.Addr().String(),
		},
	}
	if err := p.Init(context.Background(), "prom-consul", cfg, outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))); err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	done := make(chan error, 1)
	go func() { done <- p.Update(context.Background(), cfg) }()
	select {
	case <-done:
	case <-time.After(12 * time.Second):
		t.Fatal("Update hung while Consul accepted connections and never answered")
	}
}

func TestPrometheus_FailedUpdateKeepsOldDynCfg(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	p := initTestOutput(t, 8)
	defer p.Close()
	before := p.dynCfg.Load()

	cfg := map[string]any{
		"listen":        busy.Addr().String(),
		"path":          "/metrics",
		"expiration":    "60s",
		"timeout":       "1s",
		"num-workers":   1,
		"buffer-size":   8,
		"metric-prefix": "changed",
	}
	if err := p.Update(context.Background(), cfg); err == nil {
		t.Fatal("expected busy listen update to fail")
	}
	if p.dynCfg.Load() != before {
		t.Fatal("failed Update published the new dynamic config")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
