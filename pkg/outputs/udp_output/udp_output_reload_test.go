// SPDX-License-Identifier: Apache-2.0

package udp_output

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/outputs"
)

func TestUDP_RateUpdateStillDelivers(t *testing.T) {
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	u := &udpSock{}
	cfg := map[string]any{
		"address":     ln.LocalAddr().String(),
		"format":      "json",
		"buffer-size": 8,
		"rate":        "5ms",
	}
	if err := u.Init(context.Background(), "udp-rate", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	writeAndRead := func(val string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		u.Write(ctx, sampleSubscribeResponse(val), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
		if ctx.Err() != nil {
			t.Fatalf("Write(%q) stalled: %v", val, ctx.Err())
		}
		if got := readUDPPacket(t, ln, 2*time.Second); !strings.Contains(got, val) {
			t.Fatalf("packet = %q, want %q", got, val)
		}
	}

	writeAndRead("before-rate")

	cfg["rate"] = "10ms"
	if err := u.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	writeAndRead("after-rate-change")

	delete(cfg, "rate")
	if err := u.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	writeAndRead("after-rate-remove")
}

func TestUDP_WriteDoesNotBlockWhenUnresolved(t *testing.T) {
	u := &udpSock{}
	cfg := map[string]any{
		"address":        "256.256.256.256:9",
		"format":         "json",
		"buffer-size":    1,
		"retry-interval": "5s",
	}
	if err := u.Init(context.Background(), "udp-drop", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 4; i++ {
			u.Write(context.Background(), sampleSubscribeResponse("drop"), outputs.Meta{"source": "r1"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("Write blocked while UDP worker could not resolve the address")
	}
}
