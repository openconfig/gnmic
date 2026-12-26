// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"context"
	"testing"
	"time"
)

func TestSleepContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if SleepContext(ctx, time.Second) {
		t.Fatal("cancelled context should stop the wait")
	}
	if !SleepContext(context.Background(), time.Millisecond) {
		t.Fatal("completed wait should return true")
	}
	if !SleepContext(context.Background(), 0) {
		t.Fatal("zero duration should return immediately")
	}
}
