package cluster_manager

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/collector/managers/testutil"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/lockers"
	"github.com/prometheus/client_golang/prometheus"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
)

type errClusterMetricsLocker struct {
	lockers.Locker
	mu        sync.Mutex
	leader    map[string]string
	leaderErr error
	targets   map[string]string
	targetErr error
}

func (l *errClusterMetricsLocker) List(_ context.Context, prefix string) (map[string]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if strings.Contains(prefix, "/targets") {
		return l.targets, l.targetErr
	}
	return l.leader, l.leaderErr
}

func TestClusterManager_UpdateClusterMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	cm := NewClusterManager(testutil.NewTestStore(t), reg)
	cm.logger = slog.New(slog.DiscardHandler)
	cm.clusteringConfig = &config.Clustering{
		ClusterName:  "c",
		InstanceName: "instance-1",
	}
	lk := &errClusterMetricsLocker{
		leader: map[string]string{"gnmic/c/leader": "instance-1"},
		targets: map[string]string{
			"gnmic/c/targets/device-a": "instance-1",
			"gnmic/c/targets/device-b": "instance-1",
			"gnmic/c/targets/device-c": "instance-2",
		},
	}
	cm.locker = lk
	cm.registerMetrics()

	cm.updateClusterMetrics(context.Background())
	if got := promtestutil.ToFloat64(cm.stats.isLeader); got != 1 {
		t.Fatalf("is_leader after success = %v, want 1", got)
	}
	if got := promtestutil.ToFloat64(cm.stats.numberOfLockedTargets); got != 2 {
		t.Fatalf("locked targets after success = %v, want 2", got)
	}

	// Locker errors must leave gauges at their last known values and increment failure counters.
	lk.leaderErr = errors.New("leader list failed")
	lk.targetErr = errors.New("target list failed")
	cm.updateClusterMetrics(context.Background())
	if got := promtestutil.ToFloat64(cm.stats.isLeader); got != 1 {
		t.Fatalf("is_leader after both failures = %v, want previous 1", got)
	}
	if got := promtestutil.ToFloat64(cm.stats.numberOfLockedTargets); got != 2 {
		t.Fatalf("locked targets after both failures = %v, want previous 2", got)
	}
	if got := promtestutil.ToFloat64(cm.stats.lockerListFailed.WithLabelValues("leader")); got != 1 {
		t.Fatalf("leader failures = %v, want 1", got)
	}
	if got := promtestutil.ToFloat64(cm.stats.lockerListFailed.WithLabelValues("targets")); got != 1 {
		t.Fatalf("target failures = %v, want 1", got)
	}

	// Leader failure + successful empty targets list updates only number_of_locked_targets.
	lk.targetErr = nil
	lk.targets = map[string]string{}
	cm.updateClusterMetrics(context.Background())
	if got := promtestutil.ToFloat64(cm.stats.isLeader); got != 1 {
		t.Fatalf("is_leader after leader-only failure = %v, want previous 1", got)
	}
	if got := promtestutil.ToFloat64(cm.stats.numberOfLockedTargets); got != 0 {
		t.Fatalf("locked targets after empty success = %v, want 0", got)
	}

	// When another instance leads, is_leader drops to 0.
	lk.leaderErr = nil
	lk.leader = map[string]string{"gnmic/c/leader": "instance-2"}
	cm.updateClusterMetrics(context.Background())
	if got := promtestutil.ToFloat64(cm.stats.isLeader); got != 0 {
		t.Fatalf("is_leader when instance-2 leads = %v, want 0", got)
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	gotNames := map[string]bool{}
	for _, mf := range mfs {
		gotNames[mf.GetName()] = true
	}
	for _, want := range []string{
		"gnmic_cluster_is_leader",
		"gnmic_cluster_number_of_locked_targets",
		"gnmic_cluster_locker_list_failed_total",
	} {
		if !gotNames[want] {
			t.Fatalf("expected metric %q in registry, got %v", want, gotNames)
		}
	}
}

func TestClusterManager_RegisterMetricsIdempotent(t *testing.T) {
	reg := prometheus.NewRegistry()
	cm := NewClusterManager(testutil.NewTestStore(t), reg)
	cm.logger = slog.New(slog.DiscardHandler)

	cm.registerMetrics()
	cm.registerMetrics() // must not panic on duplicate registration

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	gotNames := map[string]bool{}
	for _, mf := range mfs {
		gotNames[mf.GetName()] = true
	}
	if !gotNames["gnmic_cluster_is_leader"] || !gotNames["gnmic_cluster_number_of_locked_targets"] {
		t.Fatalf("missing expected cluster metrics after double register: %v", gotNames)
	}
}

func TestClusterManager_StartMetricsLifecycle(t *testing.T) {
	tests := []struct {
		name          string
		enableMetrics bool
		wantMetrics   bool
	}{
		{name: "enabled", enableMetrics: true, wantMetrics: true},
		{name: "disabled", enableMetrics: false, wantMetrics: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()
			addr := strings.TrimPrefix(srv.URL, "http://")

			st := testutil.NewTestStore(t)
			ctx := context.Background()
			if _, err := st.Config.Set(ctx, "clustering", "clustering", &config.Clustering{
				ClusterName:       "lab",
				InstanceName:      "node1",
				TargetsWatchTimer: time.Hour,
				LeaderWaitTimer:   time.Hour,
				Locker:            map[string]any{"session-ttl": "10s"},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Config.Set(ctx, "api-server", "api-server", &config.APIServer{
				Address:       addr,
				EnableMetrics: tt.enableMetrics,
			}); err != nil {
				t.Fatal(err)
			}

			fl := testutil.NewFakeLocker()
			fl.SetLock(targetLockKey("r1", "lab"), "node1")
			l := &serviceLocker{
				FakeLocker: fl,
				services:   []*lockers.Service{{ID: "node1", Address: addr}},
			}

			reg := prometheus.NewRegistry()
			cm := NewClusterManager(st, reg)
			cm.metricsUpdatePeriod = 20 * time.Millisecond

			var wg sync.WaitGroup
			if err := cm.Start(ctx, l, &wg); err != nil {
				t.Fatalf("Start: %v", err)
			}
			t.Cleanup(func() {
				_ = cm.Stop()
				done := make(chan struct{})
				go func() { wg.Wait(); close(done) }()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("cluster manager goroutines did not stop")
				}
			})

			mfs, err := reg.Gather()
			if err != nil {
				t.Fatalf("Gather: %v", err)
			}
			gotNames := map[string]bool{}
			for _, mf := range mfs {
				gotNames[mf.GetName()] = true
			}
			if gotNames["gnmic_cluster_is_leader"] != tt.wantMetrics {
				t.Fatalf("gnmic_cluster_is_leader present = %v, want %v", gotNames["gnmic_cluster_is_leader"], tt.wantMetrics)
			}
			if gotNames["gnmic_cluster_number_of_locked_targets"] != tt.wantMetrics {
				t.Fatalf("gnmic_cluster_number_of_locked_targets present = %v, want %v", gotNames["gnmic_cluster_number_of_locked_targets"], tt.wantMetrics)
			}

			if tt.wantMetrics {
				eventually(t, "cluster metrics to report leader=1 and locked_targets=1", func() bool {
					return promtestutil.ToFloat64(cm.stats.isLeader) == 1 &&
						promtestutil.ToFloat64(cm.stats.numberOfLockedTargets) == 1
				})
			}
		})
	}
}
