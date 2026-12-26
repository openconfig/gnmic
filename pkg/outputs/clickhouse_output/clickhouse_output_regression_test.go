// SPDX-License-Identifier: Apache-2.0

package clickhouse_output

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/stretchr/testify/require"
)

func TestCloseKeepsInFlightInsert(t *testing.T) {
	openConnHook = func(*config) (driver.Conn, error) { return &fakeConn{}, nil }
	defer func() { openConnHook = nil }()

	started := make(chan struct{})
	var inserted atomic.Int64
	insertBatchHook = func(ctx context.Context, _ driver.Conn, _ *config, rows []telemetryRow) error {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-time.After(150 * time.Millisecond):
			inserted.Add(int64(len(rows)))
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { insertBatchHook = nil }()

	o := &clickhouseOutput{}
	cfg := baseOutputCfg()
	cfg["batch-size"] = 1
	cfg["flush-timer"] = "10ms"
	cfg["timeout"] = "2s"
	require.NoError(t, o.Init(context.Background(), "ch-inflight", cfg, outputs.WithConfigStore(memStore())))

	o.WriteEvent(context.Background(), &formatters.EventMsg{
		Name:      "m",
		Timestamp: time.Now().UnixNano(),
		Tags:      map[string]string{"source": "r1"},
		Values:    map[string]any{"v": 1},
	})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("insert never started")
	}
	require.NoError(t, o.Close())
	require.GreaterOrEqual(t, inserted.Load(), int64(1), "Close dropped the in-flight insert")
}

func TestCloseHungInsertIsBounded(t *testing.T) {
	openConnHook = func(*config) (driver.Conn, error) { return &fakeConn{}, nil }
	defer func() { openConnHook = nil }()

	insertBatchHook = func(ctx context.Context, _ driver.Conn, _ *config, _ []telemetryRow) error {
		<-ctx.Done()
		return ctx.Err()
	}
	defer func() { insertBatchHook = nil }()

	o := &clickhouseOutput{}
	cfg := baseOutputCfg()
	cfg["batch-size"] = 1
	cfg["flush-timer"] = "10ms"
	cfg["timeout"] = "300ms"
	require.NoError(t, o.Init(context.Background(), "ch-hung", cfg, outputs.WithConfigStore(memStore())))

	o.WriteEvent(context.Background(), &formatters.EventMsg{
		Name:      "m",
		Timestamp: time.Now().UnixNano(),
		Tags:      map[string]string{"source": "r1"},
		Values:    map[string]any{"v": 1},
	})
	time.Sleep(40 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		_ = o.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close stayed blocked on a hung ClickHouse insert")
	}
}
