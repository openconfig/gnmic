// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/config"
	zstore "github.com/zestor-dev/zestor/store"
)

func TestApplyDecodeAndTransportErrors(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)

	cases := []struct {
		name   string
		body   string
		header string
	}{
		{name: "empty body", body: ""},
		{name: "truncated section", body: `{"outputs":{"a":`},
		{name: "invalid gzip", body: "not-gzip", header: "gzip"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/config/apply", strings.NewReader(tc.body))
			if tc.header != "" {
				req.Header.Set("Content-Encoding", tc.header)
			}
			rec := httptest.NewRecorder()
			s.handleConfigApply(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if _, ok, _ := s.store.Config.Get(context.Background(), "outputs", "old"); !ok {
				t.Fatal("failed apply mutated stored configuration")
			}
		})
	}
}

func TestApplyValidationBranches(t *testing.T) {
	httpCases := map[string]string{
		"mismatched subscription name":  `{"subscriptions":{"s":{"name":"other","paths":["/"]}}}`,
		"stream subscription output":    `{"subscriptions":{"s":{"stream-subscriptions":[{"paths":["/"],"outputs":["missing"]}]}}}`,
		"processor with two types":      `{"processors":{"p":{"event-drop":{},"event-add-tag":{}}}}`,
		"processor settings not object": `{"processors":{"p":{"event-drop":"x"}}}`,
	}
	for name, body := range httpCases {
		t.Run(name, func(t *testing.T) {
			s := newApplyTestServer(t)
			defer s.store.Config.Close()
			seedApply(t, s)
			resp := postConfigApply(t, s, body)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("got %d, want 400: %s", resp.StatusCode, b)
			}
			if _, ok, _ := s.store.Config.Get(context.Background(), "outputs", "old"); !ok {
				t.Fatal("invalid request changed stored configuration")
			}
		})
	}

	direct := []struct {
		name string
		req  *ConfigApplyRequest
	}{
		{
			name: "nil subscription",
			req: &ConfigApplyRequest{
				Subscriptions: map[string]*types.SubscriptionConfig{"s": nil},
			},
		},
		{
			name: "nil tunnel match",
			req: &ConfigApplyRequest{
				Subscriptions:       map[string]*types.SubscriptionConfig{"s": {Name: "s", Paths: []string{"/"}}},
				TunnelTargetMatches: map[string]*config.TunnelTargetMatch{"m": nil},
			},
		},
		{
			name: "processor settings not object",
			req: &ConfigApplyRequest{
				Processors: map[string]map[string]any{"p": {"event-drop": "x"}},
			},
		},
	}
	for _, tc := range direct {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateApplyRequest(tc.req); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

type failGetAllStore struct{ zstore.Store[any] }

func (s failGetAllStore) GetAll(context.Context) (map[string]map[string]any, error) {
	return nil, errors.New("injected getall failure")
}

type failGetStore struct{ zstore.Store[any] }

func (s failGetStore) Get(_ context.Context, kind, name string) (any, bool, error) {
	return nil, false, errors.New("injected get failure")
}

func TestApplyStoreReadErrors(t *testing.T) {
	t.Run("getall", func(t *testing.T) {
		s := newApplyTestServer(t)
		defer s.store.Config.Close()
		seedApply(t, s)
		s.store.Config = failGetAllStore{s.store.Config}
		resp := postConfigApply(t, s, `{"outputs":{"o":{"type":"file"}}}`)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500", resp.StatusCode)
		}
	})
	t.Run("get", func(t *testing.T) {
		s := newApplyTestServer(t)
		defer s.store.Config.Close()
		seedApply(t, s)
		s.store.Config = failGetStore{s.store.Config}
		resp := postConfigApply(t, s, `{"outputs":{"o":{"type":"file"}}}`)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500", resp.StatusCode)
		}
	})
}

func TestServer_ConfigInputsCreateAndDelete(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)

	body := `{"name":"nats-in","type":"nats","address":"127.0.0.1:4222","format":"event"}`
	resp, err := http.Post(ts.URL+"/api/v1/config/inputs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create input: status %d: %s", resp.StatusCode, b)
	}

	req, err := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/config/inputs/nats-in", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete input: status %d", resp.StatusCode)
	}
}

func TestApplyGRPCKeepaliveRoundTrip(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()

	body := `{"subscriptions":{"s":{"paths":["/"]}},"targets":{"r":{"address":"r:1","subscriptions":["s"],"grpc-keepalive":{"time":"10s","timeout":"2s","permit-without-stream":true}}}}`
	resp := postConfigApply(t, s, body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("seed apply: %d %s", resp.StatusCode, b)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /config: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"PermitWithoutStream"`) || strings.Contains(rec.Body.String(), `"Time"`) {
		t.Fatalf("GET /config used exported keepalive keys: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"permit-without-stream":true`) {
		t.Fatalf("GET /config missing permit-without-stream: %s", rec.Body.String())
	}

	var snap map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	apply := map[string]any{}
	for _, k := range []string{"targets", "subscriptions", "outputs", "inputs", "processors", "tunnel-target-matches"} {
		if v, ok := snap[k]; ok {
			apply[k] = v
		}
	}
	b, err := json.Marshal(apply)
	if err != nil {
		t.Fatal(err)
	}
	resp = postConfigApply(t, s, string(b))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		got, _ := io.ReadAll(resp.Body)
		t.Fatalf("reapply GET snapshot: %d %s", resp.StatusCode, got)
	}
	v, ok, err := s.store.Config.Get(context.Background(), "targets", "r")
	if err != nil || !ok {
		t.Fatalf("get target: ok=%v err=%v", ok, err)
	}
	tc := v.(*types.TargetConfig)
	if tc.GRPCKeepalive == nil || !tc.GRPCKeepalive.PermitWithoutStream || tc.GRPCKeepalive.Time != 10*time.Second {
		t.Fatalf("keepalive after round trip: %#v", tc.GRPCKeepalive)
	}
}

func TestApplyConcurrentAssignmentAndProcessorDelete(t *testing.T) {
	s := newTestServer(t)
	seedApply(t, s)
	if _, err := s.store.Config.Set(context.Background(), "processors", "p1", map[string]any{"event-drop": map[string]any{}}); err != nil {
		t.Fatal(err)
	}

	entered, release := make(chan struct{}), make(chan struct{})
	s.store.Config = &failingApplyStore{Store: s.store.Config, beforeFailure: func() { close(entered); <-release }}

	applyDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/config/apply", strings.NewReader(failingReplacement)))
		applyDone <- rec.Code
	}()
	select {
	case <-entered:
	case code := <-applyDone:
		t.Fatalf("failed before final write (%d)", code)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("apply stalled")
	}

	assignDone := make(chan int, 1)
	deleteDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assignments", strings.NewReader(`{"assignments":[{"target":"r","member":"m1"}]}`)))
		assignDone <- rec.Code
	}()
	go func() {
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/config/processors/p1", nil))
		deleteDone <- rec.Code
	}()

	select {
	case code := <-assignDone:
		close(release)
		<-applyDone
		t.Fatalf("assignment observed a partial apply (%d)", code)
	case code := <-deleteDone:
		close(release)
		<-applyDone
		t.Fatalf("processor delete observed a partial apply (%d)", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)

	if a := <-applyDone; a != http.StatusInternalServerError {
		t.Fatalf("apply %d", a)
	}
	if a, d := <-assignDone, <-deleteDone; a != http.StatusOK || d != http.StatusOK {
		t.Fatalf("assignment %d processor delete %d", a, d)
	}
	if _, ok, _ := s.store.Config.Get(context.Background(), "assignments", "r"); !ok {
		t.Fatal("assignment was lost")
	}
	if _, ok, _ := s.store.Config.Get(context.Background(), "processors", "p1"); ok {
		t.Fatal("processor delete did not run after apply")
	}
}
