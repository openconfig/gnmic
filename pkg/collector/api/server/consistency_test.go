package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/collector/managers/testutil"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/lockers"
	zstore "github.com/zestor-dev/zestor/store"

	_ "github.com/openconfig/gnmic/pkg/outputs/file"
)

func newHTTPServer(t *testing.T, s *Server) string {
	t.Helper()
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)
	return ts.URL + "/api/v1"
}

func setConfig(t *testing.T, s *Server, kind, name string, v any) {
	t.Helper()
	if _, err := s.store.Config.Set(context.Background(), kind, name, v); err != nil {
		t.Fatal(err)
	}
}

// An output that failed to start is not running, but its config must still be
// deletable.
func TestServer_DeleteOutputThatIsNotRunning(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	setConfig(t, s, "outputs", "broken", map[string]any{"type": "no-such-type"})
	if code, body := doRequest(t, http.MethodDelete, base+"/config/outputs/broken", ""); code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	if _, ok, _ := s.store.Config.Get(context.Background(), "outputs", "broken"); ok {
		t.Fatal("DELETE returned 200 but the config is still stored")
	}
}

// Deleting and re-creating through the API, with the manager running, must
// leave the last config stored and running.
func TestServer_OutputDeleteThenPostKeepsConfig(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	var wg sync.WaitGroup
	if err := s.outputsManager.Start(nil, &wg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.outputsManager.Stop)
	post := func(i int) {
		body := fmt.Sprintf(`{"name":"o1","type":"file","file-type":"stdout","format":"json","num-workers":%d}`, i+1)
		if code, b := doRequest(t, http.MethodPost, base+"/config/outputs", body); code != http.StatusOK {
			t.Fatalf("POST %d: %s", code, b)
		}
	}
	post(0)
	for i := 1; i <= 30; i++ {
		if code, b := doRequest(t, http.MethodDelete, base+"/config/outputs/o1", ""); code != http.StatusOK {
			t.Fatalf("DELETE %d: %s", code, b)
		}
		post(i)
	}
	setConfig(t, s, "outputs", "marker", map[string]any{"type": "file", "file-type": "stdout"})
	waitFor(t, "the manager to catch up", func() bool {
		st := s.outputsManager.GetOutputState("marker")
		return st != nil && st.State == collstore.StateRunning
	})
	if _, ok, _ := s.store.Config.Get(context.Background(), "outputs", "o1"); !ok {
		t.Fatal("the re-created output was lost")
	}
	if st := s.outputsManager.GetOutputState("o1"); st == nil || st.State != collstore.StateRunning {
		t.Fatalf("o1 state = %+v, want running", st)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConfigChange_writeComparesBeforeWriting(t *testing.T) {
	ctx := context.Background()
	v := func(n int) any { return map[string]any{"v": n} }
	tests := []struct {
		name          string
		stored        any
		before, after any
		wantConflict  bool
		want          any
	}{
		{"create", nil, nil, v(1), false, v(1)},
		{"create over existing", v(9), nil, v(1), true, v(9)},
		{"update", v(1), v(1), v(2), false, v(2)},
		{"update of a changed value", v(9), v(1), v(2), true, v(9)},
		{"update of a deleted value", nil, v(1), v(2), true, nil},
		{"delete", v(1), v(1), nil, false, nil},
		{"delete of a changed value", v(9), v(1), nil, true, v(9)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := testutil.NewTestStore(t).Config
			if tt.stored != nil {
				if _, err := st.Set(ctx, "outputs", "o", tt.stored); err != nil {
					t.Fatal(err)
				}
			}
			err := configChange{"outputs", "o", tt.before, tt.after}.write(ctx, st)
			if errors.Is(err, errChangedConcurrently) != tt.wantConflict || (err != nil && !tt.wantConflict) {
				t.Fatalf("err = %v, want conflict %v", err, tt.wantConflict)
			}
			got, _, _ := st.Get(ctx, "outputs", "o")
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("stored %v, want %v", got, tt.want)
			}
		})
	}
}

// raceStore changes a value just before a write reaches the store, which is
// where a separate read and write would miss it.
type raceStore struct {
	zstore.Store[any]
	race func()
}

func (r *raceStore) Set(ctx context.Context, kind, key string, v any) (zstore.SetResult, error) {
	r.race()
	return r.Store.Set(ctx, kind, key, v)
}

func (r *raceStore) SetFn(ctx context.Context, kind, key string, fn func(any) (any, error)) (bool, error) {
	r.race()
	return r.Store.SetFn(ctx, kind, key, fn)
}

func TestConfigChange_updateIsAtomic(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewTestStore(t).Config
	if _, err := st.Set(ctx, "targets", "t", "old"); err != nil {
		t.Fatal(err)
	}
	rs := &raceStore{Store: st, race: func() { _, _ = st.Set(ctx, "targets", "t", "discovered") }}
	if err := (configChange{"targets", "t", "old", "applied"}).write(ctx, rs); !errors.Is(err, errChangedConcurrently) {
		t.Errorf("err = %v, want a conflict", err)
	}
	if v, _, _ := st.Get(ctx, "targets", "t"); v != "discovered" {
		t.Errorf("stored %v: apply overwrote a concurrent change", v)
	}
}

func TestServer_SSEDeliversReplayAndLiveEvents(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	setConfig(t, s, "outputs", "o1", map[string]any{"type": "file"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/sse/outputs", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	next := func() (string, sseEvent) {
		var typ string
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				typ = v
			}
			if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var ev sseEvent
				if err := json.Unmarshal([]byte(v), &ev); err != nil {
					t.Fatal(err)
				}
				return typ, ev
			}
		}
		t.Fatalf("stream ended: %v", sc.Err())
		return "", sseEvent{}
	}
	if typ, ev := next(); typ != "create" || ev.Name != "o1" || ev.Store != "config" {
		t.Fatalf("replay: %s %+v", typ, ev)
	}
	setConfig(t, s, "outputs", "o1", map[string]any{"type": "file", "v": 1})
	if typ, ev := next(); typ != "update" || ev.Name != "o1" {
		t.Fatalf("live config event: %s %+v", typ, ev)
	}
	if _, err := s.store.State.Set(ctx, "outputs", "o1", &collstore.OutputState{}); err != nil {
		t.Fatal(err)
	}
	if typ, ev := next(); typ != "create" || ev.Store != "state" {
		t.Fatalf("live state event: %s %+v", typ, ev)
	}
}

func TestServer_SubscriptionsState(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	setConfig(t, s, "subscriptions", "sub1", &types.SubscriptionConfig{Name: "sub1", Paths: []string{"/"}})
	setConfig(t, s, "subscriptions", "bad", "not a subscription")
	code, body := doRequest(t, http.MethodGet, base+"/subscriptions", "")
	var list []*SubscriptionResponse
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != http.StatusOK || len(list) != 1 || list[0].Name != "sub1" {
		t.Errorf("list: %d %s (%v)", code, body, err)
	}
	for id, want := range map[string]int{"sub1": 200, "missing": 404, "bad": 500} {
		if code, body := doRequest(t, http.MethodGet, base+"/subscriptions/"+id, ""); code != want {
			t.Errorf("GET %s: %d %s, want %d", id, code, body, want)
		}
	}
}

func TestServer_ConfigGetByID(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	setConfig(t, s, "outputs", "x", map[string]any{"type": "file"})
	setConfig(t, s, "inputs", "x", map[string]any{"type": "nats"})
	setConfig(t, s, "processors", "x", map[string]any{"event-drop": map[string]any{"condition": "true"}})
	for _, kind := range []string{"outputs", "inputs", "processors"} {
		for path, want := range map[string]int{"/x": 200, "": 200, "/missing": 404} {
			code, body := doRequest(t, http.MethodGet, base+"/config/"+kind+path, "")
			if code != want {
				t.Errorf("GET %s%s: %d, want %d", kind, path, code, want)
			}
			if want == 200 && !json.Valid([]byte(body)) {
				t.Errorf("GET %s%s: invalid JSON %q", kind, path, body)
			}
		}
	}
	if _, body := doRequest(t, http.MethodGet, base+"/config/processors/x", ""); !strings.Contains(body, `"type":"event-drop"`) {
		t.Errorf("processor response lacks its type: %s", body)
	}
}

func TestServer_ConfigPostRejectsInvalidBodies(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	for kind, bodies := range map[string][]string{
		"outputs":    {`{`, `null`, `{}`, `{"name":""}`, `{"name":"a"}`, `{"name":"a","type":""}`},
		"inputs":     {`{`, `null`, `{}`, `{"type":"nats"}`, `{"type":"nats","name":""}`},
		"processors": {`{`, `null`, `{}`, `{"name":"a"}`},
	} {
		for _, body := range bodies {
			if code, resp := doRequest(t, http.MethodPost, base+"/config/"+kind, body); code != http.StatusBadRequest {
				t.Errorf("POST %s %s: %d %s, want 400", kind, body, code, resp)
			}
		}
		if n, _ := s.store.Config.Count(context.Background(), kind); n != 0 {
			t.Errorf("%s: a rejected config was stored", kind)
		}
	}
}

type clusterLocker struct {
	*testutil.FakeLocker
	services []*lockers.Service
}

func (l *clusterLocker) GetServices(context.Context, string, []string) ([]*lockers.Service, error) {
	return l.services, nil
}

func TestServer_ClusterEndpoints(t *testing.T) {
	s := newTestServer(t)
	base := newHTTPServer(t, s)
	l := &clusterLocker{FakeLocker: testutil.NewFakeLocker(), services: []*lockers.Service{
		{ID: "node1-api", Address: "a:1"},
		{ID: "node2-api", Address: "b:1", Tags: []string{"__protocol=https"}},
	}}
	l.SetLock("gnmic/lab/targets/t1", "node1")
	l.SetLock("gnmic/lab/targets/t2", "node2")
	l.SetLock("gnmic/lab/targets/t3", "node2")
	s.locker = l

	for _, p := range []string{"/cluster", "/cluster/leader", "/cluster/members"} {
		if code, _ := doRequest(t, http.MethodGet, base+p, ""); code != http.StatusNotFound {
			t.Errorf("GET %s without clustering config: %d, want 404", p, code)
		}
	}

	// node2 leads, so this node must refuse leader-only operations.
	l.SetLock("gnmic/lab/leader", "node2")
	setConfig(t, s, "clustering", "clustering", &config.Clustering{
		ClusterName: "lab", InstanceName: "node1", TargetsWatchTimer: time.Hour, LeaderWaitTimer: time.Hour,
	})
	setConfig(t, s, "api-server", "api-server", &config.APIServer{Address: "127.0.0.1:1", EnableMetrics: true})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	if err := s.clusterManager.Start(ctx, l, &wg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); wg.Wait() })

	// Cluster metrics should be registered and exposed on /metrics.
	metricsURL := strings.TrimSuffix(base, "/api/v1") + "/metrics"
	code, metricsBody := doRequest(t, http.MethodGet, metricsURL, "")
	if code != http.StatusOK {
		t.Fatalf("GET /metrics: %d", code)
	}
	for _, want := range []string{
		"gnmic_cluster_is_leader",
		"gnmic_cluster_number_of_locked_targets",
	} {
		if !strings.Contains(metricsBody, want) {
			t.Errorf("GET /metrics missing %q", want)
		}
	}

	code, body := doRequest(t, http.MethodGet, base+"/cluster", "")
	var cr clusteringResponse
	if err := json.Unmarshal([]byte(body), &cr); err != nil || code != http.StatusOK {
		t.Fatalf("GET /cluster: %d %s", code, body)
	}
	if cr.Leader != "node2" || cr.NumberOfLockedTargets != 3 || len(cr.Members) != 2 {
		t.Errorf("cluster = %+v", cr)
	}
	for _, m := range cr.Members {
		want := map[string]clusterMember{
			"node1": {APIEndpoint: "http://a:1", NumberOfLockedTargets: 1},
			"node2": {APIEndpoint: "https://b:1", NumberOfLockedTargets: 2, IsLeader: true},
		}[m.Name]
		if m.APIEndpoint != want.APIEndpoint || m.NumberOfLockedTargets != want.NumberOfLockedTargets || m.IsLeader != want.IsLeader {
			t.Errorf("member = %+v, want %+v", m, want)
		}
	}
	for p, n := range map[string]int{"/cluster/leader": 1, "/cluster/members": 2} {
		code, body := doRequest(t, http.MethodGet, base+p, "")
		var members []clusterMember
		if err := json.Unmarshal([]byte(body), &members); err != nil || code != http.StatusOK || len(members) != n {
			t.Errorf("GET %s: %d %s", p, code, body)
		}
	}
	for _, r := range [][2]string{
		{http.MethodPost, "/cluster/rebalance"},
		{http.MethodDelete, "/cluster/leader"},
		{http.MethodPost, "/cluster/members/node2/drain"},
	} {
		if code, body := doRequest(t, r[0], base+r[1], ""); code != http.StatusBadRequest || !strings.Contains(body, "not leader") {
			t.Errorf("%s %s: %d %s, want 400 not leader", r[0], r[1], code, body)
		}
	}
	for _, body := range []string{`{`, `{}`, `{"target":"t1"}`} {
		if code, _ := doRequest(t, http.MethodPost, base+"/cluster/move", body); code != http.StatusBadRequest {
			t.Errorf("move %s: %d, want 400", body, code)
		}
	}
}
