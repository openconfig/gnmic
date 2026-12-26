package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	zstore "github.com/zestor-dev/zestor/store"
)

// A PATCH of a target's subscriptions or outputs must publish an update event
// and leave the previously stored value untouched: watchers and readers hold
// that pointer.
func TestServer_TargetPatchPublishesUpdate(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		check            func(*types.TargetConfig) []string
	}{
		{"subscriptions", "subscriptions", `["sub1"]`, func(c *types.TargetConfig) []string { return c.Subscriptions }},
		{"outputs", "outputs", `["out1"]`, func(c *types.TargetConfig) []string { return c.Outputs }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			ctx := context.Background()
			if _, err := s.store.Config.Set(ctx, "subscriptions", "sub1", &types.SubscriptionConfig{Name: "sub1"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Config.Set(ctx, "outputs", "out1", map[string]any{"type": "file"}); err != nil {
				t.Fatal(err)
			}
			orig := &types.TargetConfig{Name: "t1", Address: "127.0.0.1:1"}
			if _, err := s.store.Config.Set(ctx, "targets", "t1", orig); err != nil {
				t.Fatal(err)
			}
			wctx, cancel := context.WithCancel(ctx)
			defer cancel()
			ch, err := s.store.Config.Watch(wctx, "targets")
			if err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(s.router)
			t.Cleanup(ts.Close)

			code, body := doRequest(t, http.MethodPatch, ts.URL+"/api/v1/config/targets/t1/"+tc.path, tc.body)
			if code != http.StatusOK {
				t.Fatalf("status %d: %s", code, body)
			}
			select {
			case ev := <-ch:
				if ev.EventType != zstore.EventTypeUpdate {
					t.Fatalf("event %s, want update", ev.EventType)
				}
				got, ok := ev.Object.(*types.TargetConfig)
				if !ok || !slices.Equal(tc.check(got), []string{tc.path[:3] + "1"}) {
					t.Fatalf("event object %+v", ev.Object)
				}
			case <-time.After(time.Second):
				t.Fatal("no update event published")
			}
			if len(tc.check(orig)) != 0 {
				t.Fatalf("previously stored value was mutated: %v", tc.check(orig))
			}
		})
	}
}
