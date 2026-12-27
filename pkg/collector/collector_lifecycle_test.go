package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
	zstore "github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"

	_ "github.com/openconfig/gnmic/pkg/outputs/file"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// Run a whole collector, change its config through the REST API with a watch
// buffer small enough to be exceeded, check that it converges, and stop it.
func TestCollector_lifecycle(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "2")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := gomap.NewMemStore(zstore.StoreOptions[any]{})
	addr := freeAddr(t)
	for kind, v := range map[string]any{
		"global-flags": config.GlobalFlags{Encoding: "json"},
		"api-server":   &config.APIServer{Address: addr},
		"gnmi-server":  &config.GNMIServer{Address: "127.0.0.1:0"},
	} {
		if _, err := cfg.Set(ctx, kind, kind, v); err != nil {
			t.Fatal(err)
		}
	}
	c := New(ctx, cfg)
	done := make(chan error, 1)
	go func() { done <- c.Start() }()

	base := "http://" + addr + "/api/v1"
	call := func(method, path, body string) (int, string) {
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	eventually := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for: %s", what)
			}
		}
	}
	eventually("the API server", func() bool { code, _ := call(http.MethodGet, "/healthz", ""); return code == 200 })

	// apply replaces the whole config: version v has targets [v*10, v*10+20).
	apply := func(v int) {
		targets, outs := map[string]any{}, map[string]any{}
		for i := v * 10; i < v*10+20; i++ {
			targets[fmt.Sprintf("t%02d", i)] = map[string]any{"address": "127.0.0.1:1", "subscriptions": []string{"s"}}
			outs[fmt.Sprintf("o%02d", i)] = map[string]any{"type": "file", "file-type": "stdout"}
		}
		body, _ := json.Marshal(map[string]any{
			"targets":       targets,
			"outputs":       outs,
			"subscriptions": map[string]any{"s": map[string]any{"paths": []string{fmt.Sprintf("/v%d", v)}}},
		})
		if code, resp := call(http.MethodPost, "/config/apply", string(body)); code != 200 {
			t.Fatalf("apply %d: %d %s", v, code, resp)
		}
	}
	for v := range 4 {
		apply(v)
	}
	eventually("outputs and targets to match the last apply", func() bool {
		if len(c.outputsManager.ListOutputStates()) != 20 || len(c.targetsManager.ListTargetStates()) != 20 {
			return false
		}
		for i := 30; i < 50; i++ {
			o := c.outputsManager.GetOutputState(fmt.Sprintf("o%02d", i))
			if o == nil || o.State != collstore.StateRunning || c.targetsManager.Lookup(fmt.Sprintf("t%02d", i)) == nil {
				return false
			}
		}
		return true
	})
	if n, _ := cfg.Count(ctx, "outputs"); n != 20 {
		t.Errorf("%d outputs stored, want 20", n)
	}

	cancel()
	c.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the collector did not stop")
	}
}
