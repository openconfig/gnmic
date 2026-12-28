// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"

	"github.com/openconfig/gnmic/pkg/api/target"
	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/lockers"
	_ "github.com/openconfig/gnmic/pkg/lockers/all"
)

type scriptedLockSession struct {
	ctx  context.Context
	done chan struct{}
	errs chan error
}

type scriptedLocker struct {
	lockers.Locker
	leaseDuration time.Duration
	retryInterval time.Duration

	mu          sync.Mutex
	lockFn      func(ctx context.Context, key string, val []byte, attempt int) (bool, error)
	lockCalls   int
	unlockCalls int
	sessions    chan scriptedLockSession
}

func (l *scriptedLocker) LeaseDuration() time.Duration { return l.leaseDuration }
func (l *scriptedLocker) RetryInterval() time.Duration { return l.retryInterval }

func (l *scriptedLocker) Lock(ctx context.Context, key string, val []byte) (bool, error) {
	l.mu.Lock()
	l.lockCalls++
	attempt := l.lockCalls
	fn := l.lockFn
	l.mu.Unlock()
	if fn != nil {
		return fn(ctx, key, val, attempt)
	}
	return true, nil
}

func (l *scriptedLocker) KeepLock(ctx context.Context, _ string) (chan struct{}, chan error) {
	done := make(chan struct{})
	errs := make(chan error, 1)
	if l.sessions != nil {
		l.sessions <- scriptedLockSession{ctx: ctx, done: done, errs: errs}
	}
	return done, errs
}

func (l *scriptedLocker) Unlock(_ context.Context, _ string) error {
	l.mu.Lock()
	l.unlockCalls++
	l.mu.Unlock()
	return nil
}

func (l *scriptedLocker) getLockCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lockCalls
}

func (l *scriptedLocker) getUnlockCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unlockCalls
}

func getRuntimeTargetsViaAPI(t *testing.T, a *App) map[string]*runtimeTargetAPIView {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/targets", nil)
	rec := httptest.NewRecorder()
	a.handleTargetsGet(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var out map[string]*runtimeTargetAPIView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func getRuntimeTargetStatusViaAPI(a *App, id string) int {
	req := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/api/v1/targets/"+id, nil), map[string]string{"id": id})
	rec := httptest.NewRecorder()
	a.handleTargetsGet(rec, req)
	return rec.Code
}

func newClusterSubscribeTestApp(l lockers.Locker, lease, retry, subRetry time.Duration) *App {
	a := New()
	a.Config.Clustering = &config.Clustering{
		ClusterName:             "test",
		InstanceName:            "member-1",
		TargetAssignmentTimeout: lease,
	}
	a.Config.LocalFlags.SubscribeLockRetry = subRetry
	a.targetsChan = make(chan *target.Target, 8)
	a.locker = l
	return a
}

func TestPendingTargetNotExposedBeforeLeaseAcquired(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	sessions := make(chan scriptedLockSession, 1)

	locker := &scriptedLocker{
		leaseDuration: 200 * time.Millisecond,
		retryInterval: 20 * time.Millisecond,
		sessions:      sessions,
		lockFn: func(ctx context.Context, _ string, _ []byte, _ int) (bool, error) {
			entered <- struct{}{}
			select {
			case <-release:
				return true, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		},
	}
	a := newClusterSubscribeTestApp(locker, 200*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond)
	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	t.Cleanup(func() {
		a.Cfn()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("TargetSubscribeStream did not exit")
		}
	})

	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("worker did not enter Lock")
	}

	require.Empty(t, a.targetsSnapshot(), "pending target must not appear in runtime map before Lock succeeds")
	require.Empty(t, getRuntimeTargetsViaAPI(t, a), "GET /api/v1/targets must not expose pending target")
	require.Equal(t, http.StatusNotFound, getRuntimeTargetStatusViaAPI(a, tc.Name))

	close(release)

	select {
	case <-sessions:
	case <-time.After(time.Second):
		t.Fatal("worker did not acquire lease after release")
	}

	got := getRuntimeTargetsViaAPI(t, a)
	require.Contains(t, got, tc.Name, "acquired target must be exposed by GET /api/v1/targets")
	require.Equal(t, http.StatusOK, getRuntimeTargetStatusViaAPI(a, tc.Name))
}

func TestContendingLockAttemptTimesOutCleanly(t *testing.T) {
	tests := []struct {
		name   string
		lockFn func(ctx context.Context, _ string, _ []byte, _ int) (bool, error)
	}{
		{
			name: "blocking-locker",
			lockFn: func(ctx context.Context, _ string, _ []byte, _ int) (bool, error) {
				<-ctx.Done()
				return false, ctx.Err()
			},
		},
		{
			name: "polling-locker",
			lockFn: func(_ context.Context, _ string, _ []byte, _ int) (bool, error) {
				return false, nil
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			locker := &scriptedLocker{
				leaseDuration: 40 * time.Millisecond,
				retryInterval: 10 * time.Millisecond,
				lockFn:        tc.lockFn,
			}
			a := newClusterSubscribeTestApp(locker, 40*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
			t.Cleanup(a.Cfn)

			targetCfg := &types.TargetConfig{Name: "router-1"}
			a.AddTargetConfig(targetCfg)

			started := time.Now()
			done := make(chan struct{})
			go func() {
				defer close(done)
				a.TargetSubscribeStream(a.ctx, targetCfg)
			}()

			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("contending lock attempt did not time out")
			}

			elapsed := time.Since(started)
			require.GreaterOrEqual(t, elapsed, 40*time.Millisecond, "must not time out before configured lease duration")
			require.Empty(t, a.targetsSnapshot(), "timed-out attempt must not leave runtime target")
			require.Empty(t, getRuntimeTargetsViaAPI(t, a))

			a.operLock.RLock()
			_, hasCancel := a.targetsLockFn[targetCfg.Name]
			_, hasGen := a.targetLockGen[targetCfg.Name]
			a.operLock.RUnlock()
			require.False(t, hasCancel, "timed-out attempt must clean up targetsLockFn")
			require.False(t, hasGen, "timed-out attempt must clean up targetLockGen")
			if tc.name == "polling-locker" {
				require.GreaterOrEqual(t, locker.getLockCalls(), 2, "polling locker should retry before deadline")
			}
		})
	}
}

func TestTargetLockAcquireTimeoutRespectsLeaseDurationAndMargin(t *testing.T) {
	t.Run("provider-longer-than-10s", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{
			ClusterName:             "test",
			InstanceName:            "pod-1",
			TargetAssignmentTimeout: 10 * time.Second,
		}
		a.Config.LocalFlags.SubscribeLockRetry = 5 * time.Second
		a.locker = &scriptedLocker{
			leaseDuration: 30 * time.Second,
			retryInterval: 2 * time.Second,
		}
		got := a.targetLockAcquireTimeout()
		require.Equal(t, 39*time.Second, got)
	})

	t.Run("config-map-k8s-30s-lease", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{
			ClusterName:             "test",
			InstanceName:            "pod-1",
			TargetAssignmentTimeout: 10 * time.Second,
			Locker: map[string]any{
				"type":           "k8s",
				"lease-duration": "30s",
				"retry-period":   "3s",
			},
		}
		a.Config.LocalFlags.SubscribeLockRetry = 5 * time.Second
		got := a.targetLockAcquireTimeout()
		require.Equal(t, 41*time.Second, got)
	})

	t.Run("config-map-consul-default-omitted-delay", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{
			ClusterName:             "test",
			InstanceName:            "pod-1",
			TargetAssignmentTimeout: 10 * time.Second,
			Locker: map[string]any{
				"type": "consul",
			},
		}
		a.Config.LocalFlags.SubscribeLockRetry = 5 * time.Second
		// Default consul session-ttl (10s) + server lock_delay (15s) = 25s lease,
		// plus 2*2s retry + 5s subscribe retry = 34s.
		got := a.targetLockAcquireTimeout()
		require.Equal(t, 34*time.Second, got)
	})

	t.Run("config-map-consul-ttl-and-delay", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{
			ClusterName:             "test",
			InstanceName:            "pod-1",
			TargetAssignmentTimeout: 10 * time.Second,
			Locker: map[string]any{
				"type":        "consul",
				"session-ttl": "25s",
				"delay":       "5s",
				"retry-timer": "2s",
			},
		}
		a.Config.LocalFlags.SubscribeLockRetry = 5 * time.Second
		got := a.targetLockAcquireTimeout()
		require.Equal(t, 39*time.Second, got)
	})

	t.Run("config-map-redis-20s-lease", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{
			ClusterName:             "test",
			InstanceName:            "pod-1",
			TargetAssignmentTimeout: 10 * time.Second,
			Locker: map[string]any{
				"type":           "redis",
				"lease-duration": "20s",
				"retry-timer":    "2s",
			},
		}
		a.Config.LocalFlags.SubscribeLockRetry = 5 * time.Second
		got := a.targetLockAcquireTimeout()
		require.Equal(t, 29*time.Second, got)
	})

	t.Run("target-assignment-timeout-floor", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{
			ClusterName:             "test",
			InstanceName:            "pod-1",
			TargetAssignmentTimeout: 60 * time.Second,
			Locker: map[string]any{
				"type": "k8s",
			},
		}
		a.Config.LocalFlags.SubscribeLockRetry = 5 * time.Second
		got := a.targetLockAcquireTimeout()
		require.Equal(t, 60*time.Second, got)
	})

	t.Run("builtin-lockers-implement-lease-timings-provider", func(t *testing.T) {
		wantDefaultLease := map[string]time.Duration{
			"k8s":    15 * time.Second,
			"consul": 25 * time.Second,
			"redis":  10 * time.Second,
		}
		for _, lockerType := range lockers.LockerTypes {
			initFn, ok := lockers.Lockers[lockerType]
			require.True(t, ok, "missing locker %q", lockerType)
			provider, ok := initFn().(lockers.LeaseTimingsProvider)
			require.True(t, ok, "locker %q must implement LeaseTimingsProvider", lockerType)
			require.Equal(t, wantDefaultLease[lockerType], provider.LeaseDuration(), "locker %q default lease duration", lockerType)
			require.Greater(t, provider.RetryInterval(), time.Duration(0), "locker %q default retry interval", lockerType)
		}
	})

	t.Run("negative-retry-clamped-and-retry-interval-fallback", func(t *testing.T) {
		a := New()
		t.Cleanup(a.Cfn)
		a.Config.Clustering = &config.Clustering{ClusterName: "test", InstanceName: "pod-1"}
		a.Config.LocalFlags.SubscribeLockRetry = 0
		a.locker = &scriptedLocker{
			leaseDuration: 10 * time.Second,
			retryInterval: -5 * time.Second,
		}
		// Negative retry is clamped to 0, falling back to lease/4 margin (12.5s).
		require.Equal(t, 12500*time.Millisecond, a.targetLockAcquireTimeout())

		// Positive locker retry is preferred over the 10ms fallback when SubscribeLockRetry is 0.
		a.locker = &scriptedLocker{
			leaseDuration: 10 * time.Second,
			retryInterval: 2 * time.Second,
		}
		deadline := a.targetLockAcquireTimeout()
		require.Equal(t, 14*time.Second, deadline)
		require.Equal(t, 2*time.Second, a.targetLockRetryInterval(deadline))
	})
}

func TestAcquiredLeaseRemainsAlivePastAcquireDeadline(t *testing.T) {
	sessions := make(chan scriptedLockSession, 1)
	var lockCtx atomic.Pointer[context.Context]
	locker := &scriptedLocker{
		leaseDuration: 30 * time.Millisecond,
		retryInterval: 5 * time.Millisecond,
		sessions:      sessions,
		lockFn: func(ctx context.Context, _ string, _ []byte, _ int) (bool, error) {
			lockCtx.Store(&ctx)
			return true, nil
		},
	}
	a := newClusterSubscribeTestApp(locker, 30*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	t.Cleanup(func() {
		a.Cfn()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("TargetSubscribeStream did not exit")
		}
	})

	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	var sess scriptedLockSession
	select {
	case sess = <-sessions:
	case <-time.After(time.Second):
		t.Fatal("worker did not acquire lease")
	}

	// Wait well past the 45ms acquire deadline to confirm Lock's context stays
	// alive for long-lived lease sessions (such as k8s leaderelection).
	time.Sleep(120 * time.Millisecond)

	require.NoError(t, (*lockCtx.Load()).Err(), "Lock context must not expire after successful acquisition")
	require.NoError(t, sess.ctx.Err(), "KeepLock context must remain active past acquire deadline")
	require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)
}

func TestGenerationSafeCleanupDoesNotRemoveNewerTarget(t *testing.T) {
	t.Run("superseded-while-pending", func(t *testing.T) {
		gen1Entered := make(chan struct{}, 1)
		gen1AllowExit := make(chan struct{})
		var allowExitOnce sync.Once
		releaseGen1 := func() { allowExitOnce.Do(func() { close(gen1AllowExit) }) }
		sessions := make(chan scriptedLockSession, 2)

		locker := &scriptedLocker{
			leaseDuration: 500 * time.Millisecond,
			retryInterval: 20 * time.Millisecond,
			sessions:      sessions,
			lockFn: func(ctx context.Context, _ string, _ []byte, attempt int) (bool, error) {
				if attempt == 1 {
					gen1Entered <- struct{}{}
					<-ctx.Done()
					<-gen1AllowExit
					return false, ctx.Err()
				}
				return true, nil
			},
		}
		a := newClusterSubscribeTestApp(locker, 500*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond)
		tc := &types.TargetConfig{Name: "router-1"}
		a.AddTargetConfig(tc)

		gen1Done := make(chan struct{})
		gen2Done := make(chan struct{})
		t.Cleanup(func() {
			a.Cfn()
			releaseGen1()
			<-gen1Done
			<-gen2Done
		})

		go func() {
			defer close(gen1Done)
			a.TargetSubscribeStream(a.ctx, tc)
		}()
		<-gen1Entered

		go func() {
			defer close(gen2Done)
			a.TargetSubscribeStream(a.ctx, tc)
		}()

		select {
		case <-sessions:
		case <-time.After(time.Second):
			t.Fatal("generation 2 did not acquire lease")
		}
		t2, ok := a.targetByName(tc.Name)
		require.True(t, ok)

		// Now let the canceled generation 1 finish and run its cleanup.
		releaseGen1()
		select {
		case <-gen1Done:
		case <-time.After(time.Second):
			t.Fatal("generation 1 did not exit")
		}

		gotTarget, ok := a.targetByName(tc.Name)
		require.True(t, ok, "stale generation cleanup must not delete newer runtime target")
		require.Same(t, t2, gotTarget)
		require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)
		a.operLock.RLock()
		_, hasCancel := a.targetsLockFn[tc.Name]
		a.operLock.RUnlock()
		require.True(t, hasCancel, "stale generation cleanup must not delete newer targetsLockFn")
	})

	t.Run("superseded-while-active", func(t *testing.T) {
		sessions := make(chan scriptedLockSession, 2)
		locker := &scriptedLocker{
			leaseDuration: 500 * time.Millisecond,
			retryInterval: 20 * time.Millisecond,
			sessions:      sessions,
		}
		a := newClusterSubscribeTestApp(locker, 500*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond)
		tc := &types.TargetConfig{Name: "router-1"}
		a.AddTargetConfig(tc)

		gen1Done := make(chan struct{})
		gen2Done := make(chan struct{})
		t.Cleanup(func() {
			a.Cfn()
			<-gen1Done
			<-gen2Done
		})

		go func() {
			defer close(gen1Done)
			a.TargetSubscribeStream(a.ctx, tc)
		}()
		select {
		case <-sessions:
		case <-time.After(time.Second):
			t.Fatal("generation 1 did not acquire lease")
		}
		t1, ok := a.targetByName(tc.Name)
		require.True(t, ok)

		go func() {
			defer close(gen2Done)
			a.TargetSubscribeStream(a.ctx, tc)
		}()
		select {
		case <-sessions:
		case <-time.After(time.Second):
			t.Fatal("generation 2 did not acquire lease")
		}
		select {
		case <-gen1Done:
		case <-time.After(time.Second):
			t.Fatal("generation 1 did not exit after being superseded")
		}

		// Generation 1's target must be closed, while generation 2 remains active.
		select {
		case <-t1.StopChan:
		case <-time.After(time.Second):
			t.Fatal("superseded target was not closed")
		}
		t2, ok := a.targetByName(tc.Name)
		require.True(t, ok, "generation 2 must remain active")
		require.NotSame(t, t1, t2)
		require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)
	})
}

func TestCompletedLockSessionRemovesRuntimeTarget(t *testing.T) {
	sessions := make(chan scriptedLockSession, 1)
	locker := &scriptedLocker{
		leaseDuration: 200 * time.Millisecond,
		retryInterval: 20 * time.Millisecond,
		sessions:      sessions,
	}
	a := newClusterSubscribeTestApp(locker, 200*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond)
	t.Cleanup(a.Cfn)

	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	var sess scriptedLockSession
	select {
	case sess = <-sessions:
	case <-time.After(time.Second):
		t.Fatal("worker did not acquire lease")
	}

	rt, ok := a.targetByName(tc.Name)
	require.True(t, ok)
	require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)

	close(sess.done)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not exit after KeepLock done channel closed")
	}

	select {
	case <-rt.StopChan:
	case <-time.After(time.Second):
		t.Fatal("target was not closed when lock session completed")
	}
	require.Empty(t, a.targetsSnapshot())
	require.Empty(t, getRuntimeTargetsViaAPI(t, a))
	a.operLock.RLock()
	_, hasCancel := a.targetsLockFn[tc.Name]
	_, hasGen := a.targetLockGen[tc.Name]
	a.operLock.RUnlock()
	require.False(t, hasCancel)
	require.False(t, hasGen)
}

func TestLeaseLossRetryHidesPendingAndTimesOutWhenOtherMemberHoldsLease(t *testing.T) {
	sessions := make(chan scriptedLockSession, 2)
	retryEntered := make(chan struct{}, 1)
	locker := &scriptedLocker{
		leaseDuration: 50 * time.Millisecond,
		retryInterval: 10 * time.Millisecond,
		sessions:      sessions,
		lockFn: func(ctx context.Context, _ string, _ []byte, attempt int) (bool, error) {
			if attempt == 1 {
				return true, nil
			}
			select {
			case retryEntered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return false, ctx.Err()
		},
	}
	a := newClusterSubscribeTestApp(locker, 50*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond)
	t.Cleanup(a.Cfn)

	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	var sess scriptedLockSession
	select {
	case sess = <-sessions:
	case <-time.After(time.Second):
		t.Fatal("worker did not acquire initial lease")
	}
	require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)

	// Simulate lease loss while another member keeps the lease.
	sess.errs <- errors.New("lease lost to another member")

	select {
	case <-retryEntered:
	case <-time.After(time.Second):
		t.Fatal("worker did not enter retry Lock")
	}

	require.Empty(t, a.targetsSnapshot(), "retry attempt waiting for lease must not expose target in runtime map")
	require.Empty(t, getRuntimeTargetsViaAPI(t, a), "GET /api/v1/targets must not expose target during lease-loss retry")

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("lease-loss retry did not terminate after deadline")
	}

	require.Empty(t, a.targetsSnapshot())
	require.Empty(t, getRuntimeTargetsViaAPI(t, a))
	a.operLock.RLock()
	_, hasCancel := a.targetsLockFn[tc.Name]
	_, hasGen := a.targetLockGen[tc.Name]
	a.operLock.RUnlock()
	require.False(t, hasCancel)
	require.False(t, hasGen)
}

func TestLeaseLossRetryReacquiresWhenLeaseReleased(t *testing.T) {
	sessions := make(chan scriptedLockSession, 2)
	var held atomic.Bool
	locker := &scriptedLocker{
		leaseDuration: 150 * time.Millisecond,
		retryInterval: 10 * time.Millisecond,
		sessions:      sessions,
		lockFn: func(_ context.Context, _ string, _ []byte, attempt int) (bool, error) {
			if attempt == 1 {
				return true, nil
			}
			if held.Load() {
				return false, nil
			}
			return true, nil
		},
	}
	a := newClusterSubscribeTestApp(locker, 150*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	t.Cleanup(func() {
		a.Cfn()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("worker did not exit")
		}
	})

	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	var sess1 scriptedLockSession
	select {
	case sess1 = <-sessions:
	case <-time.After(time.Second):
		t.Fatal("worker did not acquire initial lease")
	}
	t1, ok := a.targetByName(tc.Name)
	require.True(t, ok)

	// Hold lease briefly across the first retry, then release it so takeover succeeds.
	held.Store(true)
	sess1.errs <- errors.New("transient renewal error")

	require.Eventually(t, func() bool {
		_, present := a.targetByName(tc.Name)
		return !present && locker.getLockCalls() >= 2
	}, time.Second, 5*time.Millisecond)
	require.Empty(t, getRuntimeTargetsViaAPI(t, a))

	held.Store(false)

	select {
	case <-sessions:
	case <-time.After(time.Second):
		t.Fatal("worker did not reacquire lease after release")
	}
	t2, ok := a.targetByName(tc.Name)
	require.True(t, ok)
	require.NotSame(t, t1, t2)
	require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)

	require.NoError(t, a.DeleteTarget(t.Context(), tc.Name))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not exit after DeleteTarget")
	}
	require.Empty(t, a.targetsSnapshot())
	require.GreaterOrEqual(t, locker.getUnlockCalls(), 2)
}

func TestDeleteTargetDuringPendingLockDoesNotResurrect(t *testing.T) {
	entered := make(chan struct{}, 1)
	locker := &scriptedLocker{
		leaseDuration: 5 * time.Second,
		retryInterval: 500 * time.Millisecond,
		lockFn: func(ctx context.Context, _ string, _ []byte, _ int) (bool, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return false, ctx.Err()
		},
	}
	// Long SubscribeLockRetry to verify cancellation exits immediately instead
	// of sleeping and resurrecting the deleted target.
	a := newClusterSubscribeTestApp(locker, 5*time.Second, 500*time.Millisecond, 5*time.Second)
	t.Cleanup(a.Cfn)

	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("worker did not enter Lock")
	}

	require.NoError(t, a.DeleteTarget(t.Context(), tc.Name))

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled lock attempt did not exit immediately after DeleteTarget")
	}

	require.Equal(t, 1, locker.getLockCalls(), "deleted target must not retry Lock")
	require.Empty(t, a.targetsSnapshot())
	require.Empty(t, getRuntimeTargetsViaAPI(t, a))
	a.operLock.RLock()
	_, hasCancel := a.targetsLockFn[tc.Name]
	_, hasGen := a.targetLockGen[tc.Name]
	a.operLock.RUnlock()
	require.False(t, hasCancel)
	require.False(t, hasGen)
}

func TestAcquireLockTimeoutBoundaryReleasesAcquiredLease(t *testing.T) {
	locker := &scriptedLocker{
		leaseDuration: 25 * time.Millisecond,
		retryInterval: 5 * time.Millisecond,
		lockFn: func(ctx context.Context, _ string, _ []byte, _ int) (bool, error) {
			// Wait for the acquisition deadline timer to cancel nctx, then
			// simulate Lock returning (true, nil) right at the timeout boundary.
			<-ctx.Done()
			return true, nil
		},
	}
	a := newClusterSubscribeTestApp(locker, 25*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	t.Cleanup(a.Cfn)

	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.TargetSubscribeStream(a.ctx, tc)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("TargetSubscribeStream did not exit after boundary timeout")
	}

	require.Equal(t, 1, locker.getUnlockCalls(), "lease acquired right as timeout fired must be released")
	require.Empty(t, a.targetsSnapshot())
	require.Empty(t, getRuntimeTargetsViaAPI(t, a))
	a.operLock.RLock()
	_, hasCancel := a.targetsLockFn[tc.Name]
	_, hasGen := a.targetLockGen[tc.Name]
	a.operLock.RUnlock()
	require.False(t, hasCancel)
	require.False(t, hasGen)
}

func TestUnlockTargetSkipsCanceledContext(t *testing.T) {
	locker := &scriptedLocker{}
	a := newClusterSubscribeTestApp(locker, time.Second, 100*time.Millisecond, 100*time.Millisecond)
	t.Cleanup(a.Cfn)

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	a.unlockTarget(canceledCtx, "router-1", a.targetLockKey("router-1"))
	require.Equal(t, 0, locker.getUnlockCalls(), "canceled shutdown context must leave keys for locker.Stop()")

	a.unlockTarget(t.Context(), "router-1", a.targetLockKey("router-1"))
	require.Equal(t, 1, locker.getUnlockCalls())
}

func TestNonClusteredTargetSubscribeStreamReplacesGenerationCleanly(t *testing.T) {
	a := New()
	t.Cleanup(a.Cfn)
	a.targetsChan = make(chan *target.Target, 4)

	tc := &types.TargetConfig{Name: "router-1"}
	a.AddTargetConfig(tc)

	a.TargetSubscribeStream(a.ctx, tc)
	t1, ok := a.targetByName(tc.Name)
	require.True(t, ok)
	require.Same(t, t1, <-a.targetsChan)
	require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)

	// Calling TargetSubscribeStream again replaces the runtime target and closes the previous one.
	a.TargetSubscribeStream(a.ctx, tc)
	t2, ok := a.targetByName(tc.Name)
	require.True(t, ok)
	require.NotSame(t, t1, t2)
	require.Same(t, t2, <-a.targetsChan)

	select {
	case <-t1.StopChan:
	case <-time.After(time.Second):
		t.Fatal("previous non-clustered target was not closed on replacement")
	}
	require.Contains(t, getRuntimeTargetsViaAPI(t, a), tc.Name)
}
