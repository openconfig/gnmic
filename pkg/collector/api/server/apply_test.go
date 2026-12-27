// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	zstore "github.com/zestor-dev/zestor/store"
)

func TestApplyRejectsInvalidReplacements(t *testing.T) {
	tests := map[string]string{
		"typo":                       `{"ouptuts":{"a":{"type":"file"}}}`,
		"typo with valid section":    `{"outputs":{"b":{"type":"file"}},"targtes":{}}`,
		"null":                       `null`,
		"null section":               `{"outputs":null}`,
		"null resource":              `{"outputs":{"a":null}}`,
		"second object":              `{} {"outputs":{}}`,
		"trailing garbage":           `{} x`,
		"duplicate section":          `{"outputs":{"a":{"type":"file"}},"outputs":{}}`,
		"empty name":                 `{"outputs":{" ":{"type":"file"}}}`,
		"mismatched name":            `{"outputs":{"a":{"name":"b","type":"file"}}}`,
		"unknown output":             `{"outputs":{"b":{"type":"unknown"}}}`,
		"invalid settings":           `{"outputs":{"b":{"type":"file","format":"proto"}}}`,
		"unknown subscription field": `{"subscriptions":{"s":{"paths":["/"],"outptus":["missing"]}}}`,
		"invalid input settings":     `{"outputs":{"o":{"type":"file"}},"inputs":{"i":{"type":"nats","format":"broken"}}}`,
		"missing input output":       `{"outputs":{"o":{"type":"file"}},"inputs":{"i":{"type":"nats","outputs":["old"]}}}`,
		"empty unknown section":      `{"ouptuts":{}}`,
		"wrong section type":         `{"outputs":[]}`,
		"wrong target name":          `{"subscriptions":{"s":{"paths":["/"]}},"targets":{"r":{"name":"r2","address":"r:1"}}}`,
		"unknown input":              `{"outputs":{"b":{"type":"file"}},"inputs":{"i":{"type":"unknown"}}}`,
		"missing processor":          `{"outputs":{"a":{"type":"file","event-processors":["missing"]}}}`,
		"unknown processor":          `{"processors":{"p":{"not-a-processor":{}}}}`,
		"invalid reference list":     `{"outputs":{"b":{"type":"file","event-processors":"p"}}}`,
		"old output omitted":         `{"subscriptions":{"s":{"paths":["/"],"outputs":["old"]}}}`,
		"invalid subscription":       `{"subscriptions":{"s":{"paths":[]}}}`,
		"null child":                 `{"subscriptions":{"s":{"stream-subscriptions":[null]}}}`,
		"missing subscription":       `{"subscriptions":{"s":{"paths":["/"]}},"targets":{"r":{"address":"r:1","subscriptions":["other"]}}}`,
		"missing target address":     `{"subscriptions":{"s":{"paths":["/"]}},"targets":{"r":{}}}`,
		"invalid tunnel regex":       `{"subscriptions":{"s":{"paths":["/"]}},"tunnel-target-matches":{"m":{"id":"["}}}`,
		"missing tunnel output":      `{"subscriptions":{"s":{"paths":["/"]}},"tunnel-target-matches":{"m":{"config":{"outputs":["old"]}}}}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			s := newApplyTestServer(t)
			defer s.store.Config.Close()
			seedApply(t, s)
			before, err := s.store.Config.GetAll(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			resp := postConfigApply(t, s, body)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("got %d, want 400", resp.StatusCode)
			}
			after, err := s.store.Config.GetAll(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Error("invalid request changed stored configuration")
			}
		})
	}
}

func seedApply(t *testing.T, s *Server) {
	t.Helper()
	if _, err := s.store.Config.Set(context.Background(), "outputs", "old", map[string]any{"type": "file"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Config.Set(context.Background(), "targets", "r", &types.TargetConfig{Name: "r", Address: "old:1"}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyReplacementAndReset(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)
	const body = `{
        "targets":{"r":{"address":"new:1","subscriptions":["s"]}},
        "subscriptions":{"s":{"paths":["/"],"mode":"stream","stream-mode":"sample","sample-interval":"10s"}},
        "outputs":{"o":{"type":"file","event-processors":["p"]}},
        "inputs":{"i":{"type":"nats","outputs":["o"]}},
        "processors":{"p":{"event-add-tag":{"add":{"a":"b"}}}},
        "tunnel-target-matches":{"rule":{"id":"^sw","type":"GNMI_GNOI","config":{"subscriptions":["s"],"outputs":["o"]}}}
    }`
	resp := postConfigApply(t, s, body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replacement returned %d", resp.StatusCode)
	}
	cfg, err := s.store.Config.GetAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg["outputs"]) != 1 || cfg["outputs"]["o"] == nil {
		t.Fatal("old output not replaced")
	}
	target := cfg["targets"]["r"].(*types.TargetConfig)
	sub := cfg["subscriptions"]["s"].(*types.SubscriptionConfig)
	if target.Name != "r" || sub.Name != "s" || sub.SampleInterval == nil || *sub.SampleInterval != 10*time.Second {
		t.Fatal("map names or duration lost")
	}
	resp = postConfigApply(t, s, "{} \n")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reset returned %d", resp.StatusCode)
	}
	for kind := range cfg {
		if n, err := s.store.Config.Count(context.Background(), kind); err != nil || n != 0 {
			t.Errorf("after reset %s count=%d err=%v", kind, n, err)
		}
	}
}

func TestApplyCorruptGzip(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b.Truncate(b.Len() - 1)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/apply", &b)
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()
	s.handleConfigApply(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("corrupt gzip returned %d", rec.Code)
	}
	if _, ok, _ := s.store.Config.Get(context.Background(), "outputs", "old"); !ok {
		t.Fatal("truncated gzip reset the configuration")
	}
}

type failingApplyStore struct {
	zstore.Store[any]
	beforeFailure func()
}

func (s *failingApplyStore) Set(ctx context.Context, kind, name string, v any) (zstore.SetResult, error) {
	if kind == "tunnel-target-matches" {
		if s.beforeFailure != nil {
			s.beforeFailure()
		}
		return zstore.SetUnchanged, errors.New("injected final write failure")
	}
	return s.Store.Set(ctx, kind, name, v)
}

const failingReplacement = `{
    "subscriptions":{"s":{"paths":["/"]}},
    "targets":{"r":{"address":"new:1"}},
    "tunnel-target-matches":{"rule":{"id":".*"}}
}`

func TestApplyFailedWrite(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)
	s.store.Config = &failingApplyStore{Store: s.store.Config}
	resp := postConfigApply(t, s, failingReplacement)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got %d", resp.StatusCode)
	}
	if v, ok, _ := s.store.Config.Get(context.Background(), "targets", "r"); !ok || v.(*types.TargetConfig).Address != "old:1" {
		t.Error("target was not restored")
	}
	if _, ok, _ := s.store.Config.Get(context.Background(), "outputs", "old"); !ok {
		t.Error("old output removed")
	}
	if _, ok, _ := s.store.Config.Get(context.Background(), "subscriptions", "s"); ok {
		t.Error("new subscription left behind")
	}
}

type failDeleteStore struct{ zstore.Store[any] }

func (s failDeleteStore) Delete(ctx context.Context, kind, name string) (bool, any, error) {
	if kind == "outputs" && name == "old" {
		return false, nil, errors.New("injected delete failure")
	}
	return s.Store.Delete(ctx, kind, name)
}

func TestApplyFailedDelete(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)
	before, err := s.store.Config.GetAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.store.Config = failDeleteStore{s.store.Config}
	resp := postConfigApply(t, s, `{"outputs":{"new":{"type":"file"}}}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got %d", resp.StatusCode)
	}
	after, err := s.store.Config.GetAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed delete left partial configuration")
	}
}

func TestApplyRollbackConflict(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)
	raw := s.store.Config
	newer := &types.TargetConfig{Name: "r", Address: "discovered:1"}
	s.store.Config = &failingApplyStore{Store: raw, beforeFailure: func() {
		if _, err := raw.Set(context.Background(), "targets", "r", newer); err != nil {
			t.Fatal(err)
		}
	}}
	resp := postConfigApply(t, s, failingReplacement)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got %d", resp.StatusCode)
	}
	message, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(message), "configuration changed concurrently") {
		t.Fatalf("rollback conflict missing in response: %s, %v", message, err)
	}
	if v, ok, _ := raw.Get(context.Background(), "targets", "r"); !ok || v != newer {
		t.Fatal("rollback overwrote a concurrent change")
	}
	if _, ok, _ := raw.Get(context.Background(), "subscriptions", "s"); ok {
		t.Error("rollback abandoned unrelated changes")
	}
}

func TestApplyConcurrentPatch(t *testing.T) {
	s := newApplyTestServer(t)
	defer s.store.Config.Close()
	seedApply(t, s)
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
	patchDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/config/targets/r/outputs", strings.NewReader(`["old"]`)))
		patchDone <- rec.Code
	}()
	select {
	case code := <-patchDone:
		close(release)
		<-applyDone
		t.Fatalf("PATCH observed a partial apply (%d)", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if a, p := <-applyDone, <-patchDone; a != 500 || p != 200 {
		t.Fatalf("apply %d PATCH %d", a, p)
	}
	v, _, _ := s.store.Config.Get(context.Background(), "targets", "r")
	tc := v.(*types.TargetConfig)
	if tc.Address != "old:1" || !reflect.DeepEqual(tc.Outputs, []string{"old"}) {
		t.Fatal("lost PATCH or failed to roll back")
	}
}
