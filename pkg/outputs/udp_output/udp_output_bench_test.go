// SPDX-License-Identifier: Apache-2.0

package udp_output

import (
	"context"
	"net"
	"testing"

	"github.com/openconfig/gnmic/pkg/outputs"
)

func BenchmarkUDPWrite(b *testing.B) {
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		buf := make([]byte, 65535)
		for {
			if _, _, err := ln.ReadFrom(buf); err != nil {
				return
			}
		}
	}()

	u := &udpSock{}
	cfg := map[string]any{
		"address":     ln.LocalAddr().String(),
		"format":      "json",
		"buffer-size": 1024,
	}
	if err := u.Init(context.Background(), "udp-bench", cfg, outputs.WithConfigStore(newStore())); err != nil {
		b.Fatal(err)
	}
	defer u.Close()

	msg := sampleSubscribeResponse("bench")
	meta := outputs.Meta{"source": "r1", "subscription-name": "sub1"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		u.Write(context.Background(), msg, meta)
	}
}
