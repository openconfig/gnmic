// © 2026 Nokia.
//
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/config"
)

const testSecret = "s3cr3t"

// seedSecrets stores testSecret as every kind of target credential.
func seedSecrets(t *testing.T, s *Server) {
	t.Helper()
	secret := testSecret
	target := func() types.TargetConfig {
		return types.TargetConfig{Name: "r1", Address: "r1:57400", Password: &secret, Token: &secret}
	}
	tc, match, tunMatch := target(), &config.TunnelTargetMatch{ID: "m1", Config: target()}, &config.TunnelTargetMatch{ID: "m1", Config: target()}
	flags := config.GlobalFlags{Encoding: "json", Password: secret, Token: secret}
	for kind, o := range map[string]struct {
		name string
		obj  any
	}{
		"targets":               {"r1", &tc},
		"tunnel-target-matches": {"m1", match},
		"tunnel-server":         {"tunnel-server", &config.TunnelServer{Targets: []*config.TunnelTargetMatch{tunMatch}}},
		"global-flags":          {"global-flags", flags},
	} {
		if _, err := s.store.Config.Set(context.Background(), kind, o.name, o.obj); err != nil {
			t.Fatal(err)
		}
	}
}

func getBody(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, err %v", url, resp.StatusCode, err)
	}
	return string(b)
}

// firstSSEData returns the data of the first event of an SSE stream.
func firstSSEData(t *testing.T, url string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			return data
		}
	}
	t.Fatalf("no event from %s: %v", url, sc.Err())
	return ""
}

func TestServer_targetSecretsAreRedacted(t *testing.T) {
	// Number of credentials each endpoint returns.
	endpoints := map[string]int{
		"/config":                          8,
		"/config/targets":                  2,
		"/config/targets/r1":               2,
		"/config/tunnel-target-matches":    2,
		"/config/tunnel-target-matches/m1": 2,
		"/sse/targets":                     2,
		"/sse/tunnel-target-matches":       2,
	}
	for _, expose := range []bool{false, true} {
		s := newTestServer(t)
		s.exposeTargetSecrets = expose
		seedSecrets(t, s)
		ts := httptest.NewServer(s.router)
		t.Cleanup(ts.Close)
		want, reject := redactedSecret, testSecret
		if expose {
			want, reject = reject, want
		}
		for path, n := range endpoints {
			get := getBody
			if strings.HasPrefix(path, "/sse/") {
				get = firstSSEData
			}
			body := get(t, ts.URL+"/api/v1"+path)
			if got := strings.Count(body, want); got != n || strings.Contains(body, reject) {
				t.Errorf("expose=%v %s: %d of %d credentials are %q: %s", expose, path, got, n, want, body)
			}
			if !json.Valid([]byte(body)) {
				t.Errorf("expose=%v %s: invalid JSON: %s", expose, path, body)
			}
		}

		// Presenting objects must not change the stored ones.
		s.exposeTargetSecrets = true
		if body := getBody(t, ts.URL+"/api/v1/config"); strings.Count(body, testSecret) != 8 {
			t.Errorf("expose=%v: stored credentials were changed: %s", expose, body)
		}
	}
}

func TestRedactTargetSecrets_empty(t *testing.T) {
	for name, v := range map[string]any{
		"nil":               nil,
		"nil target":        (*types.TargetConfig)(nil),
		"nil match":         (*config.TunnelTargetMatch)(nil),
		"nil tunnel server": (*config.TunnelServer)(nil),
		"no credentials":    map[string]any{"a": &types.TargetConfig{}, "b": config.GlobalFlags{}, "c": &config.TunnelServer{Targets: []*config.TunnelTargetMatch{nil}}},
	} {
		b, err := json.Marshal(redactTargetSecrets(v))
		if err != nil || strings.Contains(string(b), redactedSecret) {
			t.Errorf("%s: %s, %v", name, b, err)
		}
	}
}

// Creating an input used to print the request body, credentials included.
func TestServer_inputPostPrintsNothing(t *testing.T) {
	s := newTestServer(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	for _, body := range []string{
		`{"name":"in1","type":"nats","address":"nats:4222","password":"` + testSecret + `"}`,
		`{"password":"` + testSecret,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/config/inputs", strings.NewReader(body))
		s.router.ServeHTTP(httptest.NewRecorder(), req)
	}
	os.Stdout = stdout
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Errorf("printed to stdout: %s", out)
	}
}
