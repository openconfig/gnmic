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

func TestUDP_BusyRateChangeStillDelivers(t *testing.T) {
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	u := &udpSock{}
	cfg := map[string]any{
		"address":     ln.LocalAddr().String(),
		"format":      "json",
		"buffer-size": 32,
		"rate":        "50ms",
	}
	if err := u.Init(context.Background(), "udp-busy-rate", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	deadline := time.Now().Add(1500 * time.Millisecond)
	go func() {
		for time.Now().Before(deadline) {
			u.Write(context.Background(), sampleSubscribeResponse("busy"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
			time.Sleep(5 * time.Millisecond)
		}
	}()
	time.Sleep(80 * time.Millisecond)
	cfg["rate"] = "20ms"
	if err := u.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := readUDPPacket(t, ln, 2*time.Second); !strings.Contains(got, "busy") {
		t.Fatalf("packet = %q", got)
	}
}

func TestUDP_WriteDropsWhenBufferFull(t *testing.T) {
	u := &udpSock{}
	cfg := map[string]any{
		"address":        "256.256.256.256:9",
		"format":         "json",
		"buffer-size":    1,
		"retry-interval": "5s",
	}
	if err := u.Init(context.Background(), "udp-drop-fast", cfg, outputs.WithConfigStore(newStore())); err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	start := time.Now()
	for i := 0; i < 8; i++ {
		u.Write(context.Background(), sampleSubscribeResponse("drop"), outputs.Meta{"source": "r1"})
	}
	if time.Since(start) > time.Second {
		t.Fatalf("UDP Write waited on a full buffer for %s", time.Since(start))
	}
}
