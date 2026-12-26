// SPDX-License-Identifier: Apache-2.0

package influxdb_output

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func influxSample(val string) *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: time.Now().UnixNano(),
				Prefix:    &gnmi.Path{Target: "r1"},
				Update: []*gnmi.Update{{
					Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "system"}, {Name: "state"}}},
					Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: val}},
				}},
			},
		},
	}
}

func TestInfluxDB_DisableCacheStillWrites(t *testing.T) {
	var writes atomic.Int64
	var bodies atomic.Value
	bodies.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/write") {
			buf := make([]byte, 1<<16)
			n, _ := r.Body.Read(buf)
			bodies.Store(bodies.Load().(string) + string(buf[:n]))
			writes.Add(1)
		}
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
		"batch-size":          1,
		"flush-timer":         "50ms",
		"cache":               map[string]any{"type": "oc"},
		"cache-flush-timer":   "50ms",
	}
	if err := i.Init(context.Background(), "influx-cache", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer i.Close()

	delete(cfg, "cache")
	if err := i.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	i.Write(context.Background(), influxSample("after-cache-off"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(bodies.Load().(string), "after-cache-off") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("write after disabling cache never reached InfluxDB; writes=%d body=%q", writes.Load(), bodies.Load())
}

func TestInfluxDB_WriteEventHonorsCancel(t *testing.T) {
	i := &influxDBOutput{}
	cfg := map[string]any{
		"url":                 "http://127.0.0.1:9",
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "0",
		"batch-size":          1,
		"flush-timer":         "1h",
	}
	if err := i.Init(context.Background(), "influx-cancel", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer i.Close()

	// Fill the unbuffered channel by parking a writer, then cancel a second write.
	started := make(chan struct{})
	go func() {
		close(started)
		i.WriteEvent(context.Background(), &formatters.EventMsg{Name: "block", Values: map[string]any{"v": 1}})
	}()
	<-started
	time.Sleep(20 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		i.WriteEvent(ctx, &formatters.EventMsg{Name: "cancel", Values: map[string]any{"v": 2}})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("WriteEvent ignored cancellation")
	}
}

// After an outage stops the workers, an Update that changes the health-check
// period must probe right away and release them once the server is back,
// instead of dropping writes until the new period's first tick.
func TestInfluxDB_UpdateHealthPeriodReleasesWorkersAfterRecovery(t *testing.T) {
	var down atomic.Bool
	var written atomic.Value
	written.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/health"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"influxdb","status":"pass","checks":[]}`))
		case strings.Contains(r.URL.Path, "/write"):
			buf := make([]byte, 1<<16)
			n, _ := r.Body.Read(buf)
			written.Store(written.Load().(string) + string(buf[:n]))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	cfg := map[string]any{
		"url":                 srv.URL,
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "30s",
		"batch-size":          1,
		"flush-timer":         "20ms",
	}
	i := &influxDBOutput{}
	if err := i.Init(context.Background(), "influx-recover", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer i.Close()

	// Outage: a periodic health check fails and stops the workers.
	down.Store(true)
	hctx, cancel := context.WithTimeout(context.Background(), time.Second)
	if err := i.health(hctx, true); err == nil {
		t.Fatal("health check should fail while the server is down")
	}
	cancel()

	// The server recovers, then the health-check period is changed.
	down.Store(false)
	cfg["health-check-period"] = "45s"
	if err := i.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	i.Write(context.Background(), influxSample("after-recovery"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(written.Load().(string), "after-recovery") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("write after recovery was not delivered: workers still waiting for the next health check tick")
}
