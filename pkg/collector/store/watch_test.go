// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"testing"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
)

func TestWatchBufferSize(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "")
	if got := collstore.WatchBufferSize(); got != collstore.DefaultWatchBufferSize {
		t.Fatalf("unset buffer size = %d, want %d", got, collstore.DefaultWatchBufferSize)
	}

	t.Setenv(collstore.WatchBufferSizeEnv, "2048")
	if got := collstore.WatchBufferSize(); got != 2048 {
		t.Fatalf("buffer size = %d, want 2048", got)
	}

	t.Setenv(collstore.WatchBufferSizeEnv, "0")
	if got := collstore.WatchBufferSize(); got != collstore.DefaultWatchBufferSize {
		t.Fatalf("zero buffer size = %d, want default %d", got, collstore.DefaultWatchBufferSize)
	}

	t.Setenv(collstore.WatchBufferSizeEnv, "nope")
	if got := collstore.WatchBufferSize(); got != collstore.DefaultWatchBufferSize {
		t.Fatalf("invalid buffer size = %d, want default %d", got, collstore.DefaultWatchBufferSize)
	}
}
