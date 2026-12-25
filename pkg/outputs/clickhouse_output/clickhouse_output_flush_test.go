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

func TestCloseFlushesBufferedRows(t *testing.T) {
	openConnHook = func(*config) (driver.Conn, error) { return &fakeConn{}, nil }
	defer func() { openConnHook = nil }()

	var inserted atomic.Int64
	insertBatchHook = func(_ context.Context, _ driver.Conn, _ *config, rows []telemetryRow) error {
		inserted.Add(int64(len(rows)))
		return nil
	}
	defer func() { insertBatchHook = nil }()

	o := &clickhouseOutput{}
	cfg := baseOutputCfg()
	cfg["batch-size"] = 100
	cfg["flush-timer"] = "1h"
	require.NoError(t, o.Init(context.Background(), "ch-flush", cfg, outputs.WithConfigStore(memStore())))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p := o.conn.Load(); p != nil && *p != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	for i := 0; i < 5; i++ {
		o.WriteEvent(context.Background(), &formatters.EventMsg{
			Name:      "m",
			Timestamp: time.Now().UnixNano(),
			Tags:      map[string]string{"source": "r1"},
			Values:    map[string]any{"v": i},
		})
	}
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, o.Close())
	require.GreaterOrEqual(t, inserted.Load(), int64(5), "Close dropped buffered rows")
}

func TestCloseDuringInsertRetryReturnsQuickly(t *testing.T) {
	openConnHook = func(*config) (driver.Conn, error) { return &fakeConn{}, nil }
	defer func() { openConnHook = nil }()

	insertBatchHook = func(context.Context, driver.Conn, *config, []telemetryRow) error {
		return errString("insert fail")
	}
	defer func() { insertBatchHook = nil }()

	o := &clickhouseOutput{}
	cfg := baseOutputCfg()
	cfg["batch-size"] = 1
	cfg["flush-timer"] = "10ms"
	cfg["recovery-wait-time"] = "5s"
	require.NoError(t, o.Init(context.Background(), "ch-retry", cfg, outputs.WithConfigStore(memStore())))

	o.WriteEvent(context.Background(), &formatters.EventMsg{
		Name:      "m",
		Timestamp: time.Now().UnixNano(),
		Tags:      map[string]string{"source": "r1"},
		Values:    map[string]any{"v": 1},
	})
	time.Sleep(50 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		_ = o.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked in ClickHouse insert retry wait")
	}
}

type errString string

func (e errString) Error() string { return string(e) }
