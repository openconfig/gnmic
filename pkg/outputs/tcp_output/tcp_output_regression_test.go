// SPDX-License-Identifier: Apache-2.0

package tcp_output

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/outputs"
)

func TestTCP_BusyRateChangeStillDelivers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := acceptOne(t, ln)

	o := &tcpOutput{}
	cfg := map[string]any{
		"address":         ln.Addr().String(),
		"format":          "json",
		"buffer-size":     32,
		"num-workers":     1,
		"rate":            "50ms",
		"delimiter":       "\n",
		"target-template": "{{ .source }}",
	}
	if err := o.Init(context.Background(), "tcp-busy-rate", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer o.Close()

	deadline := time.Now().Add(1500 * time.Millisecond)
	go func() {
		for time.Now().Before(deadline) {
			o.Write(context.Background(), tcpSample("busy"), outputs.Meta{"source": "r1"})
			time.Sleep(5 * time.Millisecond)
		}
	}()
	time.Sleep(80 * time.Millisecond)
	cfg["rate"] = "20ms"
	if err := o.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-got:
		if !strings.Contains(line, "busy") {
			t.Fatalf("got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rate change silenced a busy TCP output")
	}
}
