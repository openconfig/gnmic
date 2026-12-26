// SPDX-License-Identifier: Apache-2.0

package outputs

import (
	"context"
	"sync"
	"time"
)

// TickLimiter is a replaceable rate limiter. Stop unblocks waiters so a
// rate-only Update cannot leave a worker parked on a stopped ticker.
type TickLimiter struct {
	ticker *time.Ticker
	stop   chan struct{}
	once   sync.Once
}

func NewTickLimiter(d time.Duration) *TickLimiter {
	if d <= 0 {
		return nil
	}
	return &TickLimiter{
		ticker: time.NewTicker(d),
		stop:   make(chan struct{}),
	}
}

func (l *TickLimiter) Stop() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		l.ticker.Stop()
		close(l.stop)
	})
}

// Wait blocks until the next tick, the limiter is stopped, or ctx ends.
// It reports whether the caller should continue.
func (l *TickLimiter) Wait(ctx context.Context) bool {
	if l == nil {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-l.stop:
		return true
	case <-l.ticker.C:
		return true
	}
}
