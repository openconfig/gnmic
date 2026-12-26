// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"context"
	"time"
)

// SleepContext waits for d or until ctx is cancelled. It reports whether the
// wait completed without cancellation.
func SleepContext(ctx context.Context, d time.Duration) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
