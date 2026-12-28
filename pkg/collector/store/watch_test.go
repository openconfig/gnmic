// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	zstore "github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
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

// Every collector watch relies on this: falling behind must not end the watch.
func TestWatchBufferOption_slowWatcherIsNotCutOff(t *testing.T) {
	t.Setenv(collstore.WatchBufferSizeEnv, "2")
	st := gomap.NewMemStore(zstore.StoreOptions[any]{})
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch, err := st.Watch(ctx, "targets", collstore.WatchBufferOption())
	if err != nil {
		t.Fatal(err)
	}
	const names, rounds = 10, 100
	for v := range rounds {
		for i := range names {
			if _, err := st.Set(ctx, "targets", fmt.Sprint(i), v); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := map[string]any{}
	for upToDate := 0; upToDate < names; {
		ev, ok := <-ch
		if !ok || ev.Err != nil {
			t.Fatalf("watch ended with %d of %d up to date: %+v", upToDate, names, ev)
		}
		got[ev.Name] = ev.Object
		upToDate = 0
		for _, v := range got {
			if v == rounds-1 {
				upToDate++
			}
		}
	}
}
