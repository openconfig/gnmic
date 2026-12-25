// SPDX-License-Identifier: Apache-2.0

package influxdb_output

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func BenchmarkInfluxDBWrite(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	i := &influxDBOutput{}
	cfg := map[string]any{
		"url":                 srv.URL,
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "0",
		"batch-size":          100,
		"flush-timer":         "50ms",
	}
	if err := i.Init(context.Background(), "influx-bench", cfg, outputs.WithConfigStore(memStore())); err != nil {
		b.Fatal(err)
	}
	defer i.Close()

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
	for n := 0; n < b.N; n++ {
		i.Write(context.Background(), msg, meta)
	}
}
