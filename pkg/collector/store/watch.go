// SPDX-License-Identifier: Apache-2.0

package store

import (
	"os"
	"strconv"
	"strings"

	zstore "github.com/zestor-dev/zestor/store"
)

const (
	// WatchBufferSizeEnv overrides the collector store watch buffer size.
	WatchBufferSizeEnv = "GNMIC_STORE_WATCH_BUFFER_SIZE"
	// DefaultWatchBufferSize is used when the environment variable is unset
	// or invalid. zestor's own default is 128.
	DefaultWatchBufferSize = 1024
)

// WatchBufferSize returns the configured store watch buffer size.
// Invalid or non-positive values fall back to DefaultWatchBufferSize.
func WatchBufferSize() int {
	raw := strings.TrimSpace(os.Getenv(WatchBufferSizeEnv))
	if raw == "" {
		return DefaultWatchBufferSize
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return DefaultWatchBufferSize
	}
	return n
}

// WatchBufferOption returns the zestor watch option used by every collector
// store watch: the configured buffer size, with coalescing. A watcher that falls
// further behind gets only the latest change of each object instead of losing
// its watch, so it still ends up with what the store holds. It may not see the
// values in between, or changes to different objects in the order they were made.
func WatchBufferOption() zstore.WatchOption[any] {
	size, coalesce := zstore.WithBufferSize[any](WatchBufferSize()), zstore.WithCoalescing[any]()
	return func(cfg *zstore.WatchCfg[any]) {
		size(cfg)
		coalesce(cfg)
	}
}
