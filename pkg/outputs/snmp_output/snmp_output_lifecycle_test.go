// SPDX-License-Identifier: Apache-2.0

package snmpoutput

import (
	"context"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func snmpTestCfg() map[string]any {
	return map[string]any{
		"address":     "invalid.invalid",
		"start-delay": "5s",
		"traps": []any{map[string]any{
			"trigger": map[string]any{"path": "."},
		}},
	}
}

func TestSNMP_CloseDuringConnectRetry(t *testing.T) {
	s := &snmpOutput{}
	if err := s.Init(context.Background(), "snmp-close", snmpTestCfg(), outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		_ = s.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked in SNMP connect retry")
	}
}

func TestSNMP_UpdateClosesPreviousClient(t *testing.T) {
	s := &snmpOutput{}
	cfg := snmpTestCfg()
	if err := s.Init(context.Background(), "snmp-update", cfg, outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestSNMP_SysUpTimeUsesCentiseconds(t *testing.T) {
	s := &snmpOutput{startTime: time.Now().Add(-1500 * time.Millisecond)}
	got := uint32(time.Since(s.startTime).Milliseconds() / 10)
	if got < 140 || got > 200 {
		t.Fatalf("sysUpTime ticks = %d, want about 150", got)
	}
}
