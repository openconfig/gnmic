// © 2026 Nokia.
//
// SPDX-License-Identifier: Apache-2.0

package nats_output

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func memStore() store.Store[any] {
	return gomap.NewMemStore(store.StoreOptions[any]{})
}

func TestNatsOutput_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     map[string]any
		wantErr bool
	}{
		{name: "decode buffer-size", cfg: map[string]any{"buffer-size": "x"}, wantErr: true},
		{name: "bad target-template", cfg: map[string]any{"target-template": "{{"}, wantErr: true},
		{name: "bad msg-template", cfg: map[string]any{"msg-template": "{{"}, wantErr: true},
		{name: "minimal empty cfg", cfg: map[string]any{}, wantErr: false},
	}
	n := &NatsOutput{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := n.Validate(tt.cfg)
			if tt.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNatsOutput_InitUpdateClose(t *testing.T) {
	n := &NatsOutput{}
	cfg := map[string]any{
		"address":           "127.0.0.1:1",
		"format":            "event",
		"buffer-size":       8,
		"connect-time-wait": "1ms",
		"num-workers":       1,
		"write-timeout":     "200ms",
	}
	if err := n.Init(context.Background(), "n1", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if s := n.String(); !strings.Contains(s, "127.0.0.1:1") {
		t.Fatalf("String: %s", s)
	}
	cfg2 := map[string]any{
		"address":           "127.0.0.1:1",
		"format":            "json",
		"buffer-size":       8,
		"connect-time-wait": "1ms",
		"num-workers":       1,
		"write-timeout":     "200ms",
	}
	if err := n.Update(context.Background(), cfg2); err != nil {
		t.Fatalf("Update: %v", err)
	}
	cfg3 := map[string]any{
		"address":           "127.0.0.1:2",
		"format":            "json",
		"buffer-size":       16,
		"connect-time-wait": "1ms",
		"num-workers":       1,
		"write-timeout":     "200ms",
	}
	if err := n.Update(context.Background(), cfg3); err != nil {
		t.Fatalf("Update swap: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = n.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Close timed out")
	}
}

func TestNatsOutput_WriteEventEnqueues(t *testing.T) {
	n := &NatsOutput{}
	cfg := map[string]any{
		"address":           "127.0.0.1:1",
		"subject":           "stage2",
		"format":            "event",
		"buffer-size":       8,
		"connect-time-wait": "1ms",
		"num-workers":       1,
		"write-timeout":     "200ms",
	}
	if err := n.Init(context.Background(), "n1", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	ev := &formatters.EventMsg{Name: "ok", Timestamp: 1, Values: map[string]any{"v": 1}}
	// Drain the worker out of the way: it is blocked in Dial, so the event
	// stays on the channel for us to observe.
	n.WriteEvent(context.Background(), ev)
	ptr := n.eventChan.Load()
	if ptr == nil || *ptr == nil {
		t.Fatal("event channel was not initialized")
	}
	select {
	case got := <-*ptr:
		if got.Name != "ok" {
			t.Fatalf("event: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("WriteEvent did not enqueue the event")
	}
}

func startTestNATSServer(t *testing.T) *server.Server {
	t.Helper()
	ns, err := server.NewServer(&server.Options{
		Host:   "127.0.0.1",
		Port:   -1,
		NoSigs: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		ns.Shutdown()
		t.Fatal("embedded NATS server did not become ready")
	}
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})
	return ns
}

func waitForNATSClients(t *testing.T, ns *server.Server, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ns.NumClients() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server %s client count = %d, want %d", ns.ClientURL(), ns.NumClients(), want)
}

func sampleNATSProtoMsg(val string) *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1700000000000000000,
				Update: []*gnmi.Update{
					{
						Path: &gnmi.Path{
							Elem: []*gnmi.PathElem{{Name: "system"}, {Name: "state"}},
						},
						Val: &gnmi.TypedValue{
							Value: &gnmi.TypedValue_StringVal{StringVal: val},
						},
					},
				},
			},
		},
	}
}

func TestNatsOutput_UpdateAddressAndNumWorkers(t *testing.T) {
	s1 := startTestNATSServer(t)
	s2 := startTestNATSServer(t)

	nc1, err := nats.Connect(s1.ClientURL())
	if err != nil {
		t.Fatalf("connect s1: %v", err)
	}
	defer nc1.Close()

	nc2, err := nats.Connect(s2.ClientURL())
	if err != nil {
		t.Fatalf("connect s2: %v", err)
	}
	defer nc2.Close()

	msgs1 := make(chan string, 16)
	sub1, err := nc1.Subscribe("telemetry", func(m *nats.Msg) {
		msgs1 <- string(m.Data)
	})
	if err != nil {
		t.Fatalf("subscribe s1: %v", err)
	}
	defer sub1.Unsubscribe()
	if err := nc1.Flush(); err != nil {
		t.Fatalf("flush s1: %v", err)
	}

	msgs2 := make(chan string, 16)
	sub2, err := nc2.Subscribe("telemetry", func(m *nats.Msg) {
		msgs2 <- string(m.Data)
	})
	if err != nil {
		t.Fatalf("subscribe s2: %v", err)
	}
	defer sub2.Unsubscribe()
	if err := nc2.Flush(); err != nil {
		t.Fatalf("flush s2: %v", err)
	}

	n := &NatsOutput{}
	cfg1 := map[string]any{
		"address":           s1.ClientURL(),
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       2,
		"connect-time-wait": "50ms",
		"num-workers":       1,
		"write-timeout":     "2s",
	}
	if err := n.Init(context.Background(), "nats-update", cfg1, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = n.Close()
		}
	})

	// 1 test subscriber + 1 worker.
	waitForNATSClients(t, s1, 2, 3*time.Second)

	n.Write(context.Background(), sampleNATSProtoMsg("before-update"), outputs.Meta{"source": "r1"})
	select {
	case got := <-msgs1:
		if !strings.Contains(got, "before-update") {
			t.Fatalf("s1 msg = %q, want substring %q", got, "before-update")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for message on s1")
	}

	// Switch to s2 and scale workers from 1 to 3.
	cfg2 := map[string]any{
		"address":           s2.ClientURL(),
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       2,
		"connect-time-wait": "50ms",
		"num-workers":       3,
		"write-timeout":     "2s",
	}
	if err := n.Update(context.Background(), cfg2); err != nil {
		t.Fatalf("Update address+workers: %v", err)
	}

	// Old worker disconnected from s1 (only test subscriber remains);
	// 3 new workers connected to s2 (1 subscriber + 3 workers).
	waitForNATSClients(t, s1, 1, 3*time.Second)
	waitForNATSClients(t, s2, 4, 3*time.Second)

	for _, val := range []string{"after-update-1", "after-update-2", "after-update-3", "after-update-4"} {
		n.Write(context.Background(), sampleNATSProtoMsg(val), outputs.Meta{"source": "r1"})
	}
	seen := make(map[string]bool)
	for len(seen) < 4 {
		select {
		case got := <-msgs2:
			for _, val := range []string{"after-update-1", "after-update-2", "after-update-3", "after-update-4"} {
				if strings.Contains(got, val) {
					seen[val] = true
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for messages on s2, received %d/4: %v", len(seen), seen)
		}
	}

	// Second Update scaling workers from 3 down to 2 and swapping buffer-size.
	cfg3 := map[string]any{
		"address":           s2.ClientURL(),
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       8,
		"connect-time-wait": "50ms",
		"num-workers":       2,
		"write-timeout":     "2s",
	}
	if err := n.Update(context.Background(), cfg3); err != nil {
		t.Fatalf("Update scale down + swap: %v", err)
	}
	waitForNATSClients(t, s2, 3, 3*time.Second)

	n.WriteEvent(context.Background(), &formatters.EventMsg{
		Name:      "after-scale-down",
		Timestamp: 1,
		Values:    map[string]any{"v": 42},
	})
	select {
	case got := <-msgs2:
		if !strings.Contains(got, "after-scale-down") {
			t.Fatalf("s2 event = %q, want substring %q", got, "after-scale-down")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WriteEvent message on s2")
	}

	closed = true
	if err := n.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitForNATSClients(t, s2, 1, 3*time.Second)
}

func TestNatsOutput_UpdateFromUnreachableBroker(t *testing.T) {
	s := startTestNATSServer(t)

	nc, err := nats.Connect(s.ClientURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()

	msgs := make(chan string, 4)
	sub, err := nc.Subscribe("telemetry", func(m *nats.Msg) {
		msgs <- string(m.Data)
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Unsubscribe()
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	n := &NatsOutput{}
	unreachableCfg := map[string]any{
		"address":           "127.0.0.1:1",
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       4,
		"connect-time-wait": "5s",
		"num-workers":       1,
		"write-timeout":     "2s",
	}
	if err := n.Init(context.Background(), "nats-rebind", unreachableCfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	// Give the initial worker a moment to enter dial/backoff.
	time.Sleep(30 * time.Millisecond)

	reachableCfg := map[string]any{
		"address":           s.ClientURL(),
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       4,
		"connect-time-wait": "50ms",
		"num-workers":       2,
		"write-timeout":     "2s",
	}
	updateDone := make(chan error, 1)
	go func() {
		updateDone <- n.Update(context.Background(), reachableCfg)
	}()
	select {
	case err := <-updateDone:
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Update blocked waiting for old worker dialing unreachable broker")
	}

	waitForNATSClients(t, s, 3, 3*time.Second)

	n.Write(context.Background(), sampleNATSProtoMsg("recovered"), outputs.Meta{"source": "r1"})
	select {
	case got := <-msgs:
		if !strings.Contains(got, "recovered") {
			t.Fatalf("msg = %q, want substring %q", got, "recovered")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for message after switching from unreachable broker")
	}
}

func TestNatsOutput_CloseDuringPublishRetryWait(t *testing.T) {
	ns := startTestNATSServer(t)

	n := &NatsOutput{}
	cfg := map[string]any{
		"address":           ns.ClientURL(),
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       4,
		"connect-time-wait": "5s",
		"num-workers":       1,
		"write-timeout":     "2s",
	}
	if err := n.Init(context.Background(), "nats-publish-retry", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	waitForNATSClients(t, ns, 1, 3*time.Second)

	ns.Shutdown()
	ns.WaitForShutdown()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n.Write(context.Background(), sampleNATSProtoMsg("during-outage"), outputs.Meta{"source": "r1"})
		time.Sleep(20 * time.Millisecond)
	}

	done := make(chan struct{})
	go func() {
		_ = n.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked in NATS publish retry wait")
	}
}
