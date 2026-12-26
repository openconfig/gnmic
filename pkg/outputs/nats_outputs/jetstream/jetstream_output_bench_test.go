// SPDX-License-Identifier: Apache-2.0

package jetstream_output

import (
	"context"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func BenchmarkJetStreamWrite(b *testing.B) {
	ns := startTestJetStreamServer(b)
	n := &jetstreamOutput{}
	cfg := map[string]any{
		"address":           ns.ClientURL(),
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       1024,
		"connect-time-wait": "50ms",
		"num-workers":       1,
		"create-stream":     map[string]any{},
	}
	st := gomap.NewMemStore(store.StoreOptions[any]{})
	if err := n.Init(context.Background(), "js-bench", cfg, outputs.WithConfigStore(st)); err != nil {
		b.Fatal(err)
	}
	defer n.Close()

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
		n.Write(context.Background(), msg, meta)
	}
}
