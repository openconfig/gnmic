package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
)

// A client that cannot keep up must keep its stream and still end up with what
// the store holds, deletes included. When the store closes, the stream must
// report it and close: it used to stay open with keepalives only, silently
// delivering nothing more.
func TestServer_SSESlowClientConverges(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "1")
	s := newTestServer(t)
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/sse/outputs?store=config", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}

	// Write far faster than the handler can encode and flush.
	const writes, names = 20000, 50
	want := map[string]int{}
	for i := range writes {
		name := fmt.Sprintf("o%d", i%names)
		if i%7 == 0 {
			_, _, err = s.store.Config.Delete(ctx, "outputs", name)
			delete(want, name)
		} else {
			_, err = s.store.Config.Set(ctx, "outputs", name, map[string]any{"type": "file", "v": i})
			want[name] = i
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// Written last, so it is also delivered last.
	if _, err := s.store.Config.Set(ctx, "outputs", "end", map[string]any{"v": writes}); err != nil {
		t.Fatal(err)
	}
	want["end"] = writes

	got := map[string]int{}
	events, sawError := 0, false
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: error") {
			if _, done := got["end"]; !done {
				t.Fatalf("stream ended after %d events instead of catching up", events)
			}
			sawError = true
		}
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || sawError {
			continue
		}
		var ev struct {
			Name      string         `json:"name"`
			EventType string         `json:"event-type"`
			Object    map[string]any `json:"object"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatal(err)
		}
		events++
		if ev.EventType == "delete" {
			delete(got, ev.Name)
			continue
		}
		got[ev.Name] = int(ev.Object["v"].(float64))
		if ev.Name == "end" {
			if !maps.Equal(got, want) {
				t.Fatalf("client has %v, store has %v", got, want)
			}
			if err := s.store.Config.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ctx.Err() != nil {
		t.Fatalf("stream still open after %d events and the store closing", events)
	}
	if !sawError {
		t.Fatalf("stream closed after %d events without an error event", events)
	}
	if events >= writes {
		t.Errorf("all %d changes were delivered; the client never fell behind", events)
	}
}
