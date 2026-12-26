// SPDX-License-Identifier: Apache-2.0

package clickhouse_output

import (
	"context"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func BenchmarkClickHouseWrite(b *testing.B) {
	openConnHook = func(*config) (driver.Conn, error) { return &fakeConn{}, nil }
	defer func() { openConnHook = nil }()

	o := &clickhouseOutput{}
	cfg := baseOutputCfg()
	cfg["batch-size"] = 100
	cfg["flush-timer"] = "50ms"
	cfg["buffer-size"] = 1024
	if err := o.Init(context.Background(), "ch-bench", cfg, outputs.WithConfigStore(memStore())); err != nil {
		b.Fatal(err)
	}
	defer o.Close()

	msg := &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1700000000000000000,
				Prefix:    &gnmi.Path{Target: "r1"},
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
