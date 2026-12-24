// © 2026 Nokia.
//
// SPDX-License-Identifier: Apache-2.0

package jetstream_output

import (
	"context"
	"strings"
	"testing"
	"time"

	"sync/atomic"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func TestJetstreamOutput_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     map[string]any
		wantErr bool
	}{
		{
			name:    "decode buffer-size",
			cfg:     map[string]any{"buffer-size": "x"},
			wantErr: true,
		},
		{
			name:    "unknown subject-format",
			cfg:     map[string]any{"stream": "s", "subject-format": "unknown"},
			wantErr: true,
		},
		{
			name: "invalid retention-policy",
			cfg: map[string]any{
				"stream":         "telemetry",
				"subject-format": "static",
				"create-stream":  map[string]any{"retention-policy": "invalid"},
			},
			wantErr: true,
		},
		{
			name: "valid minimal",
			cfg: map[string]any{
				"stream":         "telemetry",
				"subject-format": "static",
			},
			wantErr: false,
		},
	}
	n := &jetstreamOutput{}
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

func Test_isValidRetentionPolicy(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		want   bool
	}{
		{
			name:   "valid limits policy",
			policy: "limits",
			want:   true,
		},
		{
			name:   "valid workqueue policy",
			policy: "workqueue",
			want:   true,
		},
		{
			name:   "valid limits policy uppercase",
			policy: "LIMITS",
			want:   true,
		},
		{
			name:   "valid workqueue policy uppercase",
			policy: "WORKQUEUE",
			want:   true,
		},
		{
			name:   "valid limits policy mixed case",
			policy: "Limits",
			want:   true,
		},
		{
			name:   "invalid empty policy",
			policy: "",
			want:   false,
		},
		{
			name:   "invalid interest policy",
			policy: "interest",
			want:   false,
		},
		{
			name:   "invalid random string",
			policy: "invalid",
			want:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isValidRetentionPolicy(tt.policy); got != tt.want {
				t.Errorf("isValidRetentionPolicy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_retentionPolicy(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		want   nats.RetentionPolicy
	}{
		{
			name:   "workqueue policy lowercase",
			policy: "workqueue",
			want:   nats.WorkQueuePolicy,
		},
		{
			name:   "workqueue policy uppercase",
			policy: "WORKQUEUE",
			want:   nats.WorkQueuePolicy,
		},
		{
			name:   "workqueue policy mixed case",
			policy: "WorkQueue",
			want:   nats.WorkQueuePolicy,
		},
		{
			name:   "limits policy lowercase",
			policy: "limits",
			want:   nats.LimitsPolicy,
		},
		{
			name:   "limits policy uppercase",
			policy: "LIMITS",
			want:   nats.LimitsPolicy,
		},
		{
			name:   "limits policy mixed case",
			policy: "Limits",
			want:   nats.LimitsPolicy,
		},
		{
			name:   "empty string defaults to limits",
			policy: "",
			want:   nats.LimitsPolicy,
		},
		{
			name:   "invalid policy defaults to limits",
			policy: "invalid",
			want:   nats.LimitsPolicy,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retentionPolicy(tt.policy); got != tt.want {
				t.Errorf("retentionPolicy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_setDefaults(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *config
		wantErr bool
		errMsg  string
	}{
		{
			name: "missing stream name",
			cfg: &config{
				Stream: "",
			},
			wantErr: true,
			errMsg:  "missing stream name",
		},
		{
			name: "valid create-stream with limits retention",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects:  []string{"test.>"},
					Retention: "limits",
				},
			},
			wantErr: false,
		},
		{
			name: "valid create-stream with workqueue retention",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects:  []string{"test.>"},
					Retention: "workqueue",
				},
			},
			wantErr: false,
		},
		{
			name: "invalid retention policy",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects:  []string{"test.>"},
					Retention: "interest",
				},
			},
			wantErr: true,
			errMsg:  "invalid retention-policy: interest",
		},
		{
			name: "create-stream with empty retention defaults to limits",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects: []string{"test.>"},
				},
			},
			wantErr: false,
		},
		{
			name: "create-stream with uppercase WORKQUEUE retention",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects:  []string{"test.>"},
					Retention: "WORKQUEUE",
				},
			},
			wantErr: false,
		},
		{
			name: "create-stream with uppercase LIMITS retention",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects:  []string{"test.>"},
					Retention: "LIMITS",
				},
			},
			wantErr: false,
		},
		{
			name: "create-stream with invalid retention",
			cfg: &config{
				Stream: "test-stream",
				CreateStream: &createStreamConfig{
					Subjects:  []string{"test.>"},
					Retention: "invalid",
				},
			},
			wantErr: true,
			errMsg:  "invalid retention-policy: invalid",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := new(atomic.Pointer[config])
			cfg.Store(tt.cfg)
			n := &jetstreamOutput{
				cfg: cfg,
			}
			err := n.setDefaultsFor(tt.cfg)
			if tt.wantErr {
				if err == nil {
					t.Errorf("setDefaults() expected error but got nil")
					return
				}
				if tt.errMsg != "" && !strings.Contains(err.Error(), tt.errMsg) {
					t.Errorf("setDefaults() error = %v, want error containing %v", err.Error(), tt.errMsg)
				}
			} else {
				if err != nil {
					t.Errorf("setDefaults() unexpected error = %v", err)
					return
				}
				// Verify defaults were set correctly
				rcfg := cfg.Load()
				if rcfg.CreateStream != nil {
					if rcfg.CreateStream.Retention == "" {
						t.Errorf("setDefaults() did not set default retention policy")
					}
					if rcfg.CreateStream.Retention != "" && rcfg.CreateStream.Retention != "limits" && rcfg.CreateStream.Retention != "workqueue" && rcfg.CreateStream.Retention != "LIMITS" && rcfg.CreateStream.Retention != "WORKQUEUE" {
						t.Errorf("setDefaults() set invalid retention policy: %s", rcfg.CreateStream.Retention)
					}
				}
			}
		})
	}
}

func startTestJetStreamServer(t *testing.T) *server.Server {
	t.Helper()
	ns, err := server.NewServer(&server.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		NoSigs:    true,
		JetStream: true,
		StoreDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		ns.Shutdown()
		t.Fatal("embedded JetStream server did not become ready")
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

func TestJetstreamOutput_UpdateNumWorkers(t *testing.T) {
	ns := startTestJetStreamServer(t)
	n := &jetstreamOutput{}
	cfg1 := map[string]any{
		"address":           ns.ClientURL(),
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       4,
		"connect-time-wait": "50ms",
		"num-workers":       1,
		"create-stream":     map[string]any{},
	}
	st := gomap.NewMemStore(store.StoreOptions[any]{})
	if err := n.Init(context.Background(), "js-workers", cfg1, outputs.WithConfigStore(st)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	waitForNATSClients(t, ns, 1, 3*time.Second)

	cfg2 := map[string]any{
		"address":           ns.ClientURL(),
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       4,
		"connect-time-wait": "50ms",
		"num-workers":       3,
		"create-stream":     map[string]any{},
	}
	if err := n.Update(context.Background(), cfg2); err != nil {
		t.Fatalf("Update scale up: %v", err)
	}
	waitForNATSClients(t, ns, 3, 3*time.Second)

	cfg3 := map[string]any{
		"address":           ns.ClientURL(),
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       4,
		"connect-time-wait": "50ms",
		"num-workers":       2,
		"create-stream":     map[string]any{},
	}
	if err := n.Update(context.Background(), cfg3); err != nil {
		t.Fatalf("Update scale down: %v", err)
	}
	waitForNATSClients(t, ns, 2, 3*time.Second)
}

func TestJetstreamOutput_CloseDuringRetryWait(t *testing.T) {
	n := &jetstreamOutput{}
	cfg := map[string]any{
		"address":           "127.0.0.1:1",
		"stream":            "gnmic",
		"subject":           "telemetry",
		"format":            "event",
		"buffer-size":       4,
		"connect-time-wait": "5s",
		"num-workers":       1,
	}
	st := gomap.NewMemStore(store.StoreOptions[any]{})
	if err := n.Init(context.Background(), "js-retry", cfg, outputs.WithConfigStore(st)); err != nil {
		t.Fatalf("Init: %v", err)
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
		t.Fatal("Close blocked in JetStream retry wait")
	}
}
