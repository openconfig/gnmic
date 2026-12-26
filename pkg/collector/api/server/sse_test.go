package apiserver

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
)

// When the store watch behind an SSE stream overflows, the stream must report
// the error and close, so the client reconnects. It used to stay open with
// keepalives only, silently delivering nothing more.
func TestServer_SSEClosesStreamOnWatchOverflow(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "1")
	s := newTestServer(t)
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
	go func() {
		for i := range 20000 {
			if ctx.Err() != nil {
				return
			}
			_, _ = s.store.Config.Set(context.Background(), "outputs", fmt.Sprintf("o%d", i%50), map[string]any{"type": "file", "v": i})
		}
	}()

	sc := bufio.NewScanner(resp.Body)
	sawError := false
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: error") {
			sawError = true
		}
	}
	if ctx.Err() != nil {
		t.Fatal("stream stayed open after the watch overflowed")
	}
	if !sawError {
		t.Fatal("stream closed without an error event")
	}
}
