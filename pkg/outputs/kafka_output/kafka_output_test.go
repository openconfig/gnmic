// © 2026 Nokia.
//
// This code is a Contribution to the gNMIc project ("Work") made under the Google Software Grant and Corporate Contributor License Agreement ("CLA") and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia's intellectual property are granted for any other purpose.
// This code is provided on an "as is" basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package kafka_output

import (
	"context"
	"errors"
	"strings"
	"testing"
	"text/template"
	"time"

	"log/slog"

	"github.com/IBM/sarama"
	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/outputs"
	pkgutils "github.com/openconfig/gnmic/pkg/utils"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func memStore() store.Store[any] {
	return gomap.NewMemStore(store.StoreOptions[any]{})
}

func TestKafkaOutput_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     map[string]any
		wantErr bool
	}{
		{name: "decode max-retry", cfg: map[string]any{"max-retry": "x"}, wantErr: true},
		{name: "unsupported format", cfg: map[string]any{"format": "xml"}, wantErr: true},
		{name: "required-acks", cfg: map[string]any{"required-acks": "bogus"}, wantErr: true},
		{
			name: "oauthbearer without token-url",
			cfg: map[string]any{
				"sasl": map[string]any{"mechanism": "OAUTHBEARER"},
			},
			wantErr: true,
		},
		{name: "bad target-template", cfg: map[string]any{"target-template": "{{"}, wantErr: true},
		{name: "bad msg-template", cfg: map[string]any{"msg-template": "{{"}, wantErr: true},

		{
			name: "static headers",
			cfg: map[string]any{
				"add-headers": map[string]any{
					"env": "prod",
				},
			},
			wantErr: false,
		},
		{
			name: "templated headers",
			cfg: map[string]any{
				"add-headers": map[string]any{
					"sub": `{{ index .Meta "subscription-name" }}`,
				},
			},
			wantErr: false,
		},
		{
			name: "mixed headers",
			cfg: map[string]any{
				"add-headers": map[string]any{
					"env": "prod",
					"sub": `{{ index .Meta "subscription-name" }}`,
				},
			},
			wantErr: false,
		},
		{
			name: "invalid header template",
			cfg: map[string]any{
				"add-headers": map[string]any{
					"sub": "{{",
				},
			},
			wantErr: true,
		},

		{name: "valid event format", cfg: map[string]any{"format": "event"}, wantErr: false},
	}

	k := &kafkaOutput{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := k.Validate(tt.cfg)
			if tt.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestKafkaOutput_DefaultKafkaVersion(t *testing.T) {
	k := &kafkaOutput{}
	cfg := new(config)
	if err := k.setDefaultsFor(cfg); err != nil {
		t.Fatalf("setDefaultsFor: %v", err)
	}
	if cfg.KafkaVersion != defaultKafkaVersionStr {
		t.Fatalf("KafkaVersion = %q, want %q", cfg.KafkaVersion, defaultKafkaVersionStr)
	}
	scfg, err := k.createConfigFor(cfg)
	if err != nil {
		t.Fatalf("createConfigFor: %v", err)
	}
	if scfg.Version != defaultKafkaVersion {
		t.Fatalf("sarama Version = %s, want %s", scfg.Version, defaultKafkaVersion)
	}
	if scfg.Version != sarama.V2_5_0_0 {
		t.Fatalf("sarama Version = %s, want %s", scfg.Version, sarama.V2_5_0_0)
	}
}

func TestKafkaOutput_ExplicitKafkaVersion(t *testing.T) {
	k := &kafkaOutput{}
	cfg := &config{KafkaVersion: "2.1.0"}
	if err := k.setDefaultsFor(cfg); err != nil {
		t.Fatalf("setDefaultsFor: %v", err)
	}
	if cfg.KafkaVersion != "2.1.0" {
		t.Fatalf("KafkaVersion = %q, want 2.1.0", cfg.KafkaVersion)
	}
	scfg, err := k.createConfigFor(cfg)
	if err != nil {
		t.Fatalf("createConfigFor: %v", err)
	}
	if scfg.Version != sarama.V2_1_0_0 {
		t.Fatalf("sarama Version = %s, want %s", scfg.Version, sarama.V2_1_0_0)
	}
}

func TestKafkaOutput_CreateConfigDefaultVersionWithoutString(t *testing.T) {
	k := &kafkaOutput{}
	scfg, err := k.createConfigFor(&config{Name: "k1"})
	if err != nil {
		t.Fatalf("createConfigFor: %v", err)
	}
	if scfg.Version != sarama.V2_5_0_0 {
		t.Fatalf("sarama Version = %s, want %s", scfg.Version, sarama.V2_5_0_0)
	}
}

func TestKafkaOutput_InitErrors(t *testing.T) {
	k := &kafkaOutput{}
	if err := k.Init(context.Background(), "k1", map[string]any{"format": "xml"}, outputs.WithConfigStore(memStore())); err == nil {
		t.Fatal("expected format error")
	}
	if err := k.Init(context.Background(), "k1", map[string]any{"kafka-version": "x"}, outputs.WithConfigStore(memStore())); err == nil {
		t.Fatal("expected createConfig error")
	}
	badOpt := func(*outputs.OutputOptions) error { return errors.New("option error") }
	if err := k.Init(context.Background(), "k1", map[string]any{"format": "event"}, badOpt); err == nil {
		t.Fatal("expected option error")
	}
}

func TestKafkaOutput_InitUpdateClose(t *testing.T) {
	k := &kafkaOutput{}
	cfg := map[string]any{
		"address":            "127.0.0.1:1",
		"format":             "event",
		"buffer-size":        8,
		"recovery-wait-time": "1ms",
		"num-workers":        1,
		"flush-frequency":    "100ms",
		"timeout":            "500ms",
	}
	if err := k.Init(context.Background(), "k1", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if s := k.String(); !strings.Contains(s, "127.0.0.1:1") {
		t.Fatalf("String: %s", s)
	}
	// no-op style Update (same buffer / workers)
	cfg2 := map[string]any{
		"address":            "127.0.0.1:1",
		"format":             "json",
		"buffer-size":        8,
		"recovery-wait-time": "1ms",
		"num-workers":        1,
		"flush-frequency":    "100ms",
		"timeout":            "500ms",
	}
	if err := k.Update(context.Background(), cfg2); err != nil {
		t.Fatalf("Update: %v", err)
	}
	// swap channel + restart workers, including a worker-count change
	cfg3 := map[string]any{
		"address":            "127.0.0.1:2",
		"format":             "json",
		"buffer-size":        16,
		"recovery-wait-time": "1ms",
		"num-workers":        3,
		"flush-frequency":    "100ms",
		"timeout":            "500ms",
	}
	if err := k.Update(context.Background(), cfg3); err != nil {
		t.Fatalf("Update swap: %v", err)
	}
	if got := k.cfg.Load().NumWorkers; got != 3 {
		t.Fatalf("NumWorkers after scale-up = %d, want 3", got)
	}
	done := make(chan struct{})
	go func() {
		_ = k.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Close timed out")
	}
}

func TestKafkaOutput_CloseDuringRetryWait(t *testing.T) {
	k := &kafkaOutput{}
	cfg := map[string]any{
		"address":            "127.0.0.1:1",
		"format":             "event",
		"buffer-size":        8,
		"recovery-wait-time": "5s",
		"num-workers":        1,
		"flush-frequency":    "100ms",
		"timeout":            "500ms",
	}
	if err := k.Init(context.Background(), "k-retry", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	time.Sleep(20 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		_ = k.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked in Kafka retry wait")
	}
}

func TestBuildKafkaHeaders(t *testing.T) {
	tests := []struct {
		name         string
		headers      map[string]string
		wantTplCount int
		wantErr      bool
	}{
		{
			name:         "empty headers",
			headers:      nil,
			wantTplCount: 0,
			wantErr:      false,
		},
		{
			name: "static headers only",
			headers: map[string]string{
				"env":    "prod",
				"region": "us-east-1",
			},
			wantTplCount: 2,
			wantErr:      false,
		},
		{
			name: "templated headers only",
			headers: map[string]string{
				"sub":    `{{ index .Meta "subscription-name" }}`,
				"source": `{{ index .Meta "source" }}`,
			},
			wantTplCount: 2,
			wantErr:      false,
		},
		{
			name: "mixed static and templated headers",
			headers: map[string]string{
				"env": "prod",
				"sub": `{{ index .Meta "subscription-name" }}`,
			},
			wantTplCount: 2,
			wantErr:      false,
		},
		{
			name: "invalid header template",
			headers: map[string]string{
				"sub": "{{",
			},
			wantTplCount: 0,
			wantErr:      true,
		},
		{
			name: "literal header value",
			headers: map[string]string{
				"literal": "subscription-name",
			},
			wantTplCount: 1,
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headerTpls, err := buildKafkaHeaders(tt.headers)

			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(headerTpls) != tt.wantTplCount {
				t.Fatalf("expected %d header templates, got %d", tt.wantTplCount, len(headerTpls))
			}
		})
	}
}

func TestGetHeaders(t *testing.T) {
	tests := []struct {
		name          string
		addHeaders    map[string]string
		meta          outputs.Meta
		wantHeaders   map[string]string
		runtimeBadTpl bool
	}{
		{
			name:       "empty headers",
			addHeaders: nil,
			meta: outputs.Meta{
				"subscription-name": "interfaces",
				"source":            "router01",
			},
			wantHeaders: map[string]string{},
		},
		{
			name: "static headers only",
			addHeaders: map[string]string{
				"env":    "prod",
				"region": "us-east-1",
			},
			meta: outputs.Meta{
				"subscription-name": "interfaces",
			},
			wantHeaders: map[string]string{
				"env":    "prod",
				"region": "us-east-1",
			},
		},
		{
			name: "templated headers only",
			addHeaders: map[string]string{
				"sub":    `{{ index .Meta "subscription-name" }}`,
				"source": `{{ index .Meta "source" }}`,
			},
			meta: outputs.Meta{
				"subscription-name": "interfaces",
				"source":            "router01",
			},
			wantHeaders: map[string]string{
				"sub":    "interfaces",
				"source": "router01",
			},
		},
		{
			name: "mixed static and templated headers",
			addHeaders: map[string]string{
				"env": "prod",
				"sub": `{{ index .Meta "subscription-name" }}`,
			},
			meta: outputs.Meta{
				"subscription-name": "interfaces",
			},
			wantHeaders: map[string]string{
				"env": "prod",
				"sub": "interfaces",
			},
		},
		{
			name: "missing metadata renders empty value",
			addHeaders: map[string]string{
				"sub": `{{ index .Meta "subscription-name" }}`,
			},
			meta: outputs.Meta{},
			wantHeaders: map[string]string{
				"sub": "",
			},
		},
		{
			name: "missing key renders empty value",
			addHeaders: map[string]string{
				"sub": `{{ index .Meta "subscription-name" }}`,
			},
			meta: outputs.Meta{
				"source": "router01",
			},
			wantHeaders: map[string]string{
				"sub": "",
			},
		},
		{
			name: "runtime template error skips failed header",
			addHeaders: map[string]string{
				"env": "prod",
			},
			meta: outputs.Meta{
				"subscription-name": "interfaces",
			},
			wantHeaders: map[string]string{
				"env": "prod",
			},
			runtimeBadTpl: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := &kafkaOutput{
				logger: logging.DiscardLogger(),
			}

			headerTpls, err := buildKafkaHeaders(tt.addHeaders)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if tt.runtimeBadTpl {
				if headerTpls == nil {
					headerTpls = make(map[string]*template.Template)
				}

				// Parses successfully, but fails during execution because .Meta is not callable.
				headerTpls["bad"] = template.Must(
					template.New("bad").Parse(`{{ call .Meta }}`),
				)
			}

			dc := &dynConfig{
				headerTpls: headerTpls,
			}

			gotHeaders := k.getHeaders(dc, tt.meta)

			if len(gotHeaders) != len(tt.wantHeaders) {
				t.Fatalf("expected %d headers, got %d: %#v", len(tt.wantHeaders), len(gotHeaders), gotHeaders)
			}

			got := make(map[string]string, len(gotHeaders))
			for _, h := range gotHeaders {
				got[string(h.Key)] = string(h.Value)
			}

			for key, wantValue := range tt.wantHeaders {
				gotValue, ok := got[key]
				if !ok {
					t.Fatalf("expected header %q to exist, got headers %#v", key, got)
				}

				if gotValue != wantValue {
					t.Fatalf("header %q: expected value %q, got %q", key, wantValue, gotValue)
				}
			}
		})
	}
}

func startMockKafkaBroker(t *testing.T) *sarama.MockBroker {
	t.Helper()
	return startMockKafkaBrokerTopics(t, sarama.ErrNoError, "telemetry")
}

func startMockKafkaBrokerTopics(t *testing.T, produceErr sarama.KError, topics ...string) *sarama.MockBroker {
	t.Helper()
	pkgutils.SetSaramaLoggerOnce(logging.DiscardLogger(), slog.LevelWarn)
	broker := sarama.NewMockBroker(t, 1)
	setMockKafkaHandlers(t, broker, produceErr, topics...)
	return broker
}

func setMockKafkaHandlers(t *testing.T, broker *sarama.MockBroker, produceErr sarama.KError, topics ...string) {
	t.Helper()
	if len(topics) == 0 {
		topics = []string{"telemetry"}
	}
	meta := sarama.NewMockMetadataResponse(t).
		SetBroker(broker.Addr(), broker.BrokerID())
	produce := sarama.NewMockProduceResponse(t)
	for _, topic := range topics {
		meta.SetLeader(topic, 0, broker.BrokerID())
		produce.SetError(topic, 0, produceErr)
	}
	broker.SetHandlerByMap(map[string]sarama.MockResponse{
		"ApiVersionsRequest": sarama.NewMockApiVersionsResponse(t).SetApiKeys([]sarama.ApiVersionsResponseKey{
			{ApiKey: 0, MinVersion: 0, MaxVersion: 8},  // Produce
			{ApiKey: 3, MinVersion: 0, MaxVersion: 9},  // Metadata
			{ApiKey: 18, MinVersion: 0, MaxVersion: 3}, // ApiVersions
		}),
		"MetadataRequest": meta,
		"ProduceRequest":  produce,
	})
}

func mockKafkaCfg(addr string) map[string]any {
	return map[string]any{
		"address":            addr,
		"topic":              "telemetry",
		"format":             "json",
		"buffer-size":        16,
		"recovery-wait-time": "50ms",
		"num-workers":        1,
		"flush-frequency":    "10ms",
		"timeout":            "2s",
	}
}

func waitForKafkaProduce(t *testing.T, broker *sarama.MockBroker, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, rr := range broker.History() {
			if _, ok := rr.Request.(*sarama.ProduceRequest); ok {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for Kafka produce request")
}

func waitForMetricIncrease(t *testing.T, timeout time.Duration, start float64, read func() float64) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if read() > start {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for metric increase")
}

func sentSuccess(name string) float64 {
	return testutil.ToFloat64(kafkaNumberOfSentMsgs.WithLabelValues(name, name+"-0"))
}

func sentFail(name, reason string) float64 {
	return testutil.ToFloat64(kafkaNumberOfFailSendMsgs.WithLabelValues(name, name+"-0", reason))
}

func writeTimeoutFail(name string) float64 {
	return testutil.ToFloat64(kafkaNumberOfFailSendMsgs.WithLabelValues(name, name, "timeout"))
}

func closeKafkaOutput(t *testing.T, k *kafkaOutput) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = k.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("Close timed out")
	}
}

func sampleKafkaSubscribeResponse(val string) *gnmi.SubscribeResponse {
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

func TestKafkaOutput_AsyncCloseWhenBrokerDown(t *testing.T) {
	broker := startMockKafkaBroker(t)
	k := &kafkaOutput{}
	cfg := map[string]any{
		"address":            broker.Addr(),
		"topic":              "telemetry",
		"format":             "json",
		"buffer-size":        512,
		"recovery-wait-time": "50ms",
		"num-workers":        1,
		"flush-frequency":    "10ms",
		"timeout":            "2s",
		"max-retry":          1,
	}
	if err := k.Init(context.Background(), "k-async-close", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	brokerClosed := false
	t.Cleanup(func() {
		_ = k.Close()
		if !brokerClosed {
			broker.Close()
		}
	})

	k.Write(context.Background(), sampleKafkaSubscribeResponse("before-down"), outputs.Meta{"source": "r1"})
	waitForKafkaProduce(t, broker, 5*time.Second)

	broker.Close()
	brokerClosed = true

	for i := 0; i < 400; i++ {
		k.Write(context.Background(), sampleKafkaSubscribeResponse("during-down"), outputs.Meta{"source": "r1"})
	}
	time.Sleep(100 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		_ = k.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("Close blocked while async producer was stalled with the broker down")
	}
}

func TestKafkaOutput_UpdateWithoutChannelSwap(t *testing.T) {
	broker := startMockKafkaBroker(t)
	k := &kafkaOutput{}
	cfg := map[string]any{
		"address":            broker.Addr(),
		"topic":              "telemetry",
		"format":             "json",
		"buffer-size":        512,
		"recovery-wait-time": "50ms",
		"num-workers":        1,
		"flush-frequency":    "10ms",
		"timeout":            "2s",
		"max-retry":          1,
	}
	if err := k.Init(context.Background(), "k-update-noswap", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	brokerClosed := false
	t.Cleanup(func() {
		_ = k.Close()
		if !brokerClosed {
			broker.Close()
		}
	})

	broker.Close()
	brokerClosed = true
	for i := 0; i < 400; i++ {
		k.Write(context.Background(), sampleKafkaSubscribeResponse("queued"), outputs.Meta{"source": "r1"})
	}
	time.Sleep(100 * time.Millisecond)

	cfg2 := map[string]any{
		"address":            broker.Addr(),
		"topic":              "telemetry",
		"format":             "json",
		"buffer-size":        512,
		"recovery-wait-time": "50ms",
		"num-workers":        2,
		"flush-frequency":    "10ms",
		"timeout":            "2s",
		"max-retry":          1,
	}
	done := make(chan error, 1)
	go func() {
		done <- k.Update(context.Background(), cfg2)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("Update spun while draining the unchanged message channel")
	}
}

func TestKafkaOutput_AsyncProduce(t *testing.T) {
	broker := startMockKafkaBrokerTopics(t, sarama.ErrNoError, "telemetry", "gnmic_sub1_r1")
	defer broker.Close()

	reg := prometheus.NewRegistry()
	k := &kafkaOutput{}
	cfg := mockKafkaCfg(broker.Addr())
	cfg["insert-key"] = true
	cfg["enable-metrics"] = true
	cfg["debug"] = true
	cfg["add-target"] = "overwrite"
	cfg["msg-template"] = `{"ok":true}`
	cfg["topic-prefix"] = "gnmic"
	cfg["add-headers"] = map[string]any{
		"source": `{{ index .Meta "source" }}`,
	}
	if err := k.Init(context.Background(), "k-async-produce", cfg, outputs.WithConfigStore(memStore()), outputs.WithRegistry(reg)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { closeKafkaOutput(t, k) })

	before := sentSuccess("k-async-produce")
	k.Write(context.Background(), nil, nil)
	k.WriteEvent(context.Background(), nil)
	k.Write(context.Background(), sampleKafkaSubscribeResponse("async-ok"), outputs.Meta{
		"source":            "r1",
		"subscription-name": "sub1",
	})
	waitForKafkaProduce(t, broker, 5*time.Second)
	waitForMetricIncrease(t, 5*time.Second, before, func() float64 { return sentSuccess("k-async-produce") })
}

func TestKafkaOutput_SyncProduce(t *testing.T) {
	broker := startMockKafkaBrokerTopics(t, sarama.ErrNoError, "telemetry", "gnmic_sub1_r1")
	defer broker.Close()

	reg := prometheus.NewRegistry()
	k := &kafkaOutput{}
	cfg := mockKafkaCfg(broker.Addr())
	cfg["sync-producer"] = true
	cfg["insert-key"] = true
	cfg["enable-metrics"] = true
	cfg["debug"] = true
	cfg["topic-prefix"] = "gnmic"
	cfg["required-acks"] = "wait-for-all"
	cfg["compression-codec"] = "gzip"
	if err := k.Init(context.Background(), "k-sync-produce", cfg, outputs.WithConfigStore(memStore()), outputs.WithRegistry(reg)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { closeKafkaOutput(t, k) })

	before := sentSuccess("k-sync-produce")
	k.Write(context.Background(), sampleKafkaSubscribeResponse("sync-ok"), outputs.Meta{
		"source":            "r1",
		"subscription-name": "sub1",
	})
	waitForKafkaProduce(t, broker, 5*time.Second)
	waitForMetricIncrease(t, 5*time.Second, before, func() float64 { return sentSuccess("k-sync-produce") })
}

func TestKafkaOutput_AsyncProduceError(t *testing.T) {
	broker := startMockKafkaBrokerTopics(t, sarama.ErrUnknownTopicOrPartition, "telemetry")
	defer broker.Close()

	reg := prometheus.NewRegistry()
	k := &kafkaOutput{}
	cfg := mockKafkaCfg(broker.Addr())
	cfg["enable-metrics"] = true
	cfg["debug"] = true
	cfg["max-retry"] = 1
	if err := k.Init(context.Background(), "k-async-error", cfg, outputs.WithConfigStore(memStore()), outputs.WithRegistry(reg)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { closeKafkaOutput(t, k) })

	before := sentFail("k-async-error", "send_error")
	k.Write(context.Background(), sampleKafkaSubscribeResponse("async-err"), outputs.Meta{"source": "r1"})
	waitForMetricIncrease(t, 5*time.Second, before, func() float64 { return sentFail("k-async-error", "send_error") })
}

func TestKafkaOutput_SyncProduceErrorAndRecover(t *testing.T) {
	broker := startMockKafkaBrokerTopics(t, sarama.ErrUnknownTopicOrPartition, "telemetry")
	defer broker.Close()

	reg := prometheus.NewRegistry()
	k := &kafkaOutput{}
	cfg := mockKafkaCfg(broker.Addr())
	cfg["sync-producer"] = true
	cfg["enable-metrics"] = true
	cfg["debug"] = true
	cfg["max-retry"] = 1
	if err := k.Init(context.Background(), "k-sync-error", cfg, outputs.WithConfigStore(memStore()), outputs.WithRegistry(reg)); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { closeKafkaOutput(t, k) })

	beforeFail := sentFail("k-sync-error", "send_error")
	k.Write(context.Background(), sampleKafkaSubscribeResponse("sync-err"), outputs.Meta{"source": "r1"})
	waitForMetricIncrease(t, 5*time.Second, beforeFail, func() float64 { return sentFail("k-sync-error", "send_error") })

	setMockKafkaHandlers(t, broker, sarama.ErrNoError, "telemetry")
	beforeSuccess := sentSuccess("k-sync-error")
	k.Write(context.Background(), sampleKafkaSubscribeResponse("sync-recovered"), outputs.Meta{"source": "r1"})
	waitForMetricIncrease(t, 5*time.Second, beforeSuccess, func() float64 { return sentSuccess("k-sync-error") })
}

func TestKafkaOutput_WriteGuards(t *testing.T) {
	broker := startMockKafkaBroker(t)
	brokerClosed := false
	defer func() {
		if !brokerClosed {
			broker.Close()
		}
	}()

	k := &kafkaOutput{}
	cfg := mockKafkaCfg(broker.Addr())
	cfg["buffer-size"] = 1
	cfg["timeout"] = "50ms"
	cfg["debug"] = true
	cfg["enable-metrics"] = true
	reg := prometheus.NewRegistry()
	if err := k.Init(context.Background(), "k-write-guards", cfg, outputs.WithConfigStore(memStore()), outputs.WithRegistry(reg)); err != nil {
		t.Fatalf("Init: %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	k.Write(cancelled, sampleKafkaSubscribeResponse("cancelled"), outputs.Meta{"source": "r1"})

	broker.Close()
	brokerClosed = true
	before := writeTimeoutFail("k-write-guards")
	for i := 0; i < 300; i++ {
		k.Write(context.Background(), sampleKafkaSubscribeResponse("fill"), outputs.Meta{"source": "r1"})
	}
	waitForMetricIncrease(t, 5*time.Second, before, func() float64 { return writeTimeoutFail("k-write-guards") })

	closeKafkaOutput(t, k)
	k.Write(context.Background(), sampleKafkaSubscribeResponse("after-close"), outputs.Meta{"source": "r1"})
}

func TestKafkaOutput_UpdateChannelSwapDrainsQueued(t *testing.T) {
	broker := startMockKafkaBroker(t)
	k := &kafkaOutput{}
	cfg := mockKafkaCfg(broker.Addr())
	cfg["buffer-size"] = 8
	if err := k.Init(context.Background(), "k-update-swap", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() {
		closeKafkaOutput(t, k)
	})

	broker.Close()
	for i := 0; i < 4; i++ {
		k.Write(context.Background(), sampleKafkaSubscribeResponse("queued"), outputs.Meta{"source": "r1"})
	}

	cfg2 := mockKafkaCfg(broker.Addr())
	cfg2["buffer-size"] = 16
	cfg2["num-workers"] = 2
	done := make(chan error, 1)
	go func() {
		done <- k.Update(context.Background(), cfg2)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("Update timed out while swapping the message channel")
	}
}

func TestKafkaOutput_SyncCloseDuringRetryWait(t *testing.T) {
	k := &kafkaOutput{}
	cfg := map[string]any{
		"address":            "127.0.0.1:1",
		"format":             "event",
		"sync-producer":      true,
		"buffer-size":        8,
		"recovery-wait-time": "5s",
		"num-workers":        1,
		"flush-frequency":    "100ms",
		"timeout":            "500ms",
	}
	if err := k.Init(context.Background(), "k-sync-retry", cfg, outputs.WithConfigStore(memStore())); err != nil {
		t.Fatalf("Init: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	closeKafkaOutput(t, k)
}

func TestSleepContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if outputs.SleepContext(ctx, time.Second) {
		t.Fatal("expected cancelled sleep to return false")
	}
	if !outputs.SleepContext(context.Background(), time.Millisecond) {
		t.Fatal("expected completed sleep to return true")
	}
}
