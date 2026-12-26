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

// WatchBufferOption returns the zestor watch option for the configured buffer size.
func WatchBufferOption() zstore.WatchOption[any] {
	return zstore.WithBufferSize[any](WatchBufferSize())
}
