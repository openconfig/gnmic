// SPDX-License-Identifier: Apache-2.0

package influxdb_output

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/outputs"
)

// newSilentInfluxServer accepts writes and never replies. Handlers stay blocked
// until the test ends, then return so httptest.Server.Close does not wait out a
// fixed sleep.
func newSilentInfluxServer(t *testing.T) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(done)
		srv.Close()
	})
	return srv
}

func TestInfluxDB_MultiEventWriteUsesOneTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	defer close(block)

	i := &influxDBOutput{}
	cfg := map[string]any{
		"url":                 srv.URL,
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "0",
		"batch-size":          1,
		"flush-timer":         "1h",
	}
	if err := i.Init(context.Background(), "influx-budget", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer i.Close()

	updates := make([]*gnmi.Update, 0, 10)
	for n := 0; n < 10; n++ {
		updates = append(updates, &gnmi.Update{
			Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "if"}, {Name: "state"}}},
			Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: "x"}},
		})
	}
	msg := &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: time.Now().UnixNano(),
				Prefix:    &gnmi.Path{Target: "r1"},
				Update:    updates,
			},
		},
	}
	start := time.Now()
	i.Write(context.Background(), msg, outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("multi-event Write took %s, want about one timeout", elapsed)
	}
}

func TestInfluxDB_CacheFlushTimerChangeKeepsData(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/write") {
			buf := make([]byte, 1<<16)
			n, _ := r.Body.Read(buf)
			mu.Lock()
			bodies = append(bodies, string(buf[:n]))
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := map[string]any{
		"url":                 srv.URL,
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "0",
		"batch-size":          1,
		"flush-timer":         "50ms",
		"cache":               map[string]any{"type": "oc"},
		"cache-flush-timer":   "1h",
	}
	i := &influxDBOutput{}
	if err := i.Init(context.Background(), "influx-flush", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer i.Close()

	i.Write(context.Background(), influxSample("cached-before-timer"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	time.Sleep(30 * time.Millisecond)
	cfg["cache-flush-timer"] = "50ms"
	if err := i.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := strings.Join(bodies, "")
		mu.Unlock()
		if strings.Contains(got, "cached-before-timer") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("changing cache-flush-timer discarded cached data")
}

func TestInfluxDB_UpdateClientRebuildDoesNotHang(t *testing.T) {
	silent := newSilentInfluxServer(t)

	i := &influxDBOutput{}
	cfg := map[string]any{
		"url":                 silent.URL,
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "0",
		"batch-size":          1,
		"flush-timer":         "20ms",
	}
	if err := i.Init(context.Background(), "influx-rebuild", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer i.Close()

	i.Write(context.Background(), influxSample("stuck"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	time.Sleep(50 * time.Millisecond)

	cfg["token"] = "t2"
	cfg["health-check-period"] = "30s"
	done := make(chan error, 1)
	go func() { done <- i.Update(context.Background(), cfg) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Update hung rebuilding the client against a silent server")
	}
}

func TestInfluxDB_CloseAndUpdateWithCacheDuringOutage(t *testing.T) {
	silent := newSilentInfluxServer(t)

	cfg := map[string]any{
		"url":                 silent.URL,
		"org":                 "o",
		"bucket":              "b",
		"token":               "t",
		"health-check-period": "0",
		"batch-size":          1,
		"flush-timer":         "20ms",
		"cache":               map[string]any{"type": "oc"},
		"cache-flush-timer":   "20ms",
	}
	i := &influxDBOutput{}
	if err := i.Init(context.Background(), "influx-cache-outage", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}

	i.Write(context.Background(), influxSample("cached"), outputs.Meta{"source": "r1", "subscription-name": "sub1"})
	time.Sleep(50 * time.Millisecond)

	cfg["cache-flush-timer"] = "30ms"
	done := make(chan error, 1)
	go func() { done <- i.Update(context.Background(), cfg) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Update hung flushing the cache during an outage")
	}

	closed := make(chan struct{})
	go func() {
		_ = i.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung flushing the cache during an outage")
	}
}
