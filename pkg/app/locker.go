// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openconfig/gnmic/pkg/lockers"
	"github.com/openconfig/gnmic/pkg/logging"
)

const (
	defaultTargetLockTimeout     = 10 * time.Second
	defaultK8sLeaseDuration      = 15 * time.Second
	defaultConsulSessionTTL      = 10 * time.Second
	defaultConsulDelay           = 5 * time.Second
	defaultConsulServerLockDelay = 15 * time.Second
	maxConsulDelay               = 60 * time.Second
	defaultRedisLeaseDuration    = 10 * time.Second
	defaultLockerRetryInterval   = 2 * time.Second
)

type lockerTimingConfig struct {
	Type          string        `mapstructure:"type"`
	LeaseDuration time.Duration `mapstructure:"lease-duration"`
	SessionTTL    time.Duration `mapstructure:"session-ttl"`
	Delay         time.Duration `mapstructure:"delay"`
	RetryPeriod   time.Duration `mapstructure:"retry-period"`
	RetryTimer    time.Duration `mapstructure:"retry-timer"`
}

func (a *App) targetLockKey(s string) string {
	if a.Config == nil || a.Config.Clustering == nil {
		return s
	}
	if s == "" {
		return s
	}
	return fmt.Sprintf("gnmic/%s/targets/%s", a.Config.Clustering.ClusterName, s)
}

func (a *App) lockerTimings() (lease, retry time.Duration) {
	if provider, ok := a.locker.(lockers.LeaseTimingsProvider); ok {
		lease = provider.LeaseDuration()
		retry = provider.RetryInterval()
	}
	if lease <= 0 && a.Config != nil && a.Config.Clustering != nil && len(a.Config.Clustering.Locker) > 0 {
		lease, retry = lockerTimingsFromMap(a.Config.Clustering.Locker)
	}
	if lease < 0 {
		lease = 0
	}
	if retry < 0 {
		retry = 0
	}
	return lease, retry
}

// targetLockAcquireTimeout returns a finite deadline for acquiring a target
// lock that exceeds the configured locker lease duration plus retry margin so
// a contender does not give up before an expired lease can be taken over.
func (a *App) targetLockAcquireTimeout() time.Duration {
	lease, lockerRetry := a.lockerTimings()
	var subRetry, assignTimeout time.Duration

	if a.Config != nil {
		if a.Config.LocalFlags.SubscribeLockRetry > 0 {
			subRetry = a.Config.LocalFlags.SubscribeLockRetry
		}
		if a.Config.Clustering != nil && a.Config.Clustering.TargetAssignmentTimeout > 0 {
			assignTimeout = a.Config.Clustering.TargetAssignmentTimeout
		}
	}

	if lease > 0 {
		margin := 2*lockerRetry + subRetry
		if margin <= 0 {
			margin = max(lease/4, time.Millisecond)
		}
		deadline := lease + margin
		if assignTimeout > deadline {
			deadline = assignTimeout
		}
		return deadline
	}

	if assignTimeout > 0 {
		return assignTimeout + subRetry
	}
	return defaultTargetLockTimeout + subRetry
}

func lockerTimingsFromMap(raw map[string]any) (lease, retry time.Duration) {
	var cfg lockerTimingConfig
	if err := lockers.DecodeConfig(raw, &cfg); err != nil {
		return 0, 0
	}
	switch strings.ToLower(cfg.Type) {
	case "k8s":
		lease = cfg.LeaseDuration
		if lease <= 0 {
			lease = defaultK8sLeaseDuration
		}
		retry = cfg.RetryPeriod
		if retry <= 0 {
			retry = cfg.RetryTimer
		}
		if retry <= 0 {
			retry = min(defaultLockerRetryInterval, lease/4)
		}
	case "consul":
		ttl := cfg.SessionTTL
		if ttl <= 0 {
			ttl = defaultConsulSessionTTL
		}
		// When Delay is 0, Consul omits lock_delay and applies its 15s server default.
		var delay time.Duration
		switch {
		case cfg.Delay < 0:
			delay = defaultConsulDelay
		case cfg.Delay == 0:
			delay = defaultConsulServerLockDelay
		case cfg.Delay > maxConsulDelay:
			delay = maxConsulDelay
		default:
			delay = cfg.Delay
		}
		lease = ttl + delay
		retry = cfg.RetryTimer
		if retry <= 0 {
			retry = defaultLockerRetryInterval
		}
	case "redis":
		lease = cfg.LeaseDuration
		if lease <= 0 {
			lease = defaultRedisLeaseDuration
		}
		retry = cfg.RetryTimer
		if retry <= 0 {
			retry = defaultLockerRetryInterval
		}
	default:
		lease = max(cfg.LeaseDuration, cfg.SessionTTL)
		if cfg.Delay > 0 {
			lease += min(cfg.Delay, maxConsulDelay)
		}
		retry = max(cfg.RetryPeriod, cfg.RetryTimer)
	}
	return lease, retry
}

func (a *App) targetLockRetryInterval(deadline time.Duration) time.Duration {
	if a.Config != nil && a.Config.LocalFlags.SubscribeLockRetry > 0 {
		return a.Config.LocalFlags.SubscribeLockRetry
	}
	_, lockerRetry := a.lockerTimings()
	if lockerRetry > 0 {
		return max(min(lockerRetry, deadline/4), time.Millisecond)
	}
	return max(min(10*time.Millisecond, deadline/4), time.Millisecond)
}

func (a *App) unlockTarget(ctx context.Context, name, lockKey string) {
	// Skip Unlock when ctx is already canceled: lockers drop the key from local
	// tracking before remote release, which would prevent locker.Stop() from
	// releasing it during shutdown.
	if a.locker == nil || ctx.Err() != nil {
		return
	}
	if err := a.locker.Unlock(ctx, lockKey); err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "failed to release target lock", "target", name)
	}
}
