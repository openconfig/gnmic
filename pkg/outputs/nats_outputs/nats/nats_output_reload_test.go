// SPDX-License-Identifier: Apache-2.0

package nats_output

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func TestNatsOutput_UpdatePreservesName(t *testing.T) {
	n := &NatsOutput{}
	cfg := map[string]any{
		"address":           "127.0.0.1:1",
		"format":            "event",
		"buffer-size":       8,
		"connect-time-wait": "1ms",
		"num-workers":       1,
		"write-timeout":     "200ms",
	}
	if err := n.Init(context.Background(), "stable-nats", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if err := n.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := n.cfg.Load().Name; got != "stable-nats" {
		t.Fatalf("name = %q, want stable-nats", got)
	}
}

func TestNatsOutput_CloseDuringConnectRetryWait(t *testing.T) {
	n := &NatsOutput{}
	cfg := map[string]any{
		"address":           "127.0.0.1:1",
		"subject":           "telemetry",
		"format":            "json",
		"buffer-size":       4,
		"connect-time-wait": "5s",
		"num-workers":       1,
		"write-timeout":     "200ms",
	}
	if err := n.Init(context.Background(), "nats-connect-retry", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		_ = n.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked in NATS connect retry wait")
	}
}

func TestNatsOutput_CloseDuringPublishRetryWaitForcesError(t *testing.T) {
	ns, err := server.NewServer(&server.Options{
		Host:       "127.0.0.1",
		Port:       -1,
		NoSigs:     true,
		MaxPayload: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("server not ready")
	}
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})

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
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	waitForNATSClients(t, ns, 1, 3*time.Second)

	n.Write(context.Background(), sampleNATSProtoMsg(strings.Repeat("x", 256)), outputs.Meta{"source": "r1"})
	time.Sleep(50 * time.Millisecond)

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
