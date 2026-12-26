// SPDX-License-Identifier: Apache-2.0

package prometheus_output

import (
	"context"
	"testing"

	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func BenchmarkPrometheusWrite(b *testing.B) {
	p := initTestOutput(b, 1024)
	defer p.Close()

	msg := makeSubscribeResponse(1)
	meta := outputs.Meta{"source": "r1", "subscription-name": "sub1"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p.Write(context.Background(), msg, meta)
	}
}

func BenchmarkPrometheusWriteEvent(b *testing.B) {
	p := initTestOutput(b, 1024)
	defer p.Close()

	ev := &formatters.EventMsg{
		Name:      "bench",
		Timestamp: 1,
		Tags:      map[string]string{"source": "r1"},
		Values:    map[string]any{"v": 1},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p.WriteEvent(context.Background(), ev)
	}
}
