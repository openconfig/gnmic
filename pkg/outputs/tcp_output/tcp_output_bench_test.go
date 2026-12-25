// SPDX-License-Identifier: Apache-2.0

package tcp_output

import (
	"context"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func BenchmarkTCPWrite(b *testing.B) {
	addr, stop := freeTCPListener(b)
	defer stop()

	o := &tcpOutput{}
	cfg := map[string]any{
		"address":         addr,
		"format":          "json",
		"buffer-size":     1024,
		"num-workers":     1,
		"target-template": "{{ .source }}",
	}
	if err := o.Init(context.Background(), "tcp-bench", cfg, outputs.WithConfigStore(newStore())); err != nil {
		b.Fatal(err)
	}
	defer o.Close()

	msg := &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1700000000000000000,
				Update: []*gnmi.Update{{
					Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "system"}, {Name: "state"}}},
					Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: "bench"}},
				}},
			},
		},
	}
	meta := outputs.Meta{"source": "r1", "subscription-name": "sub1"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		o.Write(context.Background(), msg, meta)
	}
}
