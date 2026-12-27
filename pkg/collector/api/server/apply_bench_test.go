package apiserver

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
)

func benchApplyRequest(n, version int) *ConfigApplyRequest {
	req := &ConfigApplyRequest{
		Targets:       make(map[string]*types.TargetConfig, n),
		Subscriptions: map[string]*types.SubscriptionConfig{},
		Outputs:       map[string]map[string]any{"prom": {"type": "prometheus", "listen": ":9804"}},
	}
	for _, s := range []string{"ifaces", "bgp", "sys"} {
		req.Subscriptions[s] = &types.SubscriptionConfig{Name: s, Paths: []string{"/" + s}, Mode: "STREAM", StreamMode: "SAMPLE"}
	}
	for i := range n {
		name := fmt.Sprintf("t%05d", i)
		req.Targets[name] = &types.TargetConfig{
			Name: name, Address: "10.0.0.1:57400", Timeout: 10 * time.Second,
			Subscriptions: []string{"ifaces", "bgp", "sys"}, Outputs: []string{"prom"},
			EventTags: map[string]string{"v": strconv.Itoa(version)},
		}
	}
	return req
}

func BenchmarkApplyConfig(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		b.Run(fmt.Sprintf("initial/%d", n), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				s := newTestServer(b)
				req := benchApplyRequest(n, 0)
				b.StartTimer()
				if err := s.applyConfig(context.Background(), req); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("unchanged/%d", n), func(b *testing.B) {
			s := newTestServer(b)
			if err := s.applyConfig(context.Background(), benchApplyRequest(n, 0)); err != nil {
				b.Fatal(err)
			}
			req := benchApplyRequest(n, 0)
			for b.Loop() {
				if err := s.applyConfig(context.Background(), req); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("all-changed/%d", n), func(b *testing.B) {
			s := newTestServer(b)
			reqs := [2]*ConfigApplyRequest{benchApplyRequest(n, 0), benchApplyRequest(n, 1)}
			if err := s.applyConfig(context.Background(), reqs[0]); err != nil {
				b.Fatal(err)
			}
			for i := 1; b.Loop(); i++ {
				if err := s.applyConfig(context.Background(), reqs[i%2]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
