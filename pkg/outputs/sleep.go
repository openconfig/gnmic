// SPDX-License-Identifier: Apache-2.0

package outputs

import (
	"context"
	"time"

	"github.com/openconfig/gnmic/pkg/utils"
)

// SleepContext waits for d or until ctx is cancelled. It reports whether the
// wait completed without cancellation.
func SleepContext(ctx context.Context, d time.Duration) bool {
	return utils.SleepContext(ctx, d)
}
