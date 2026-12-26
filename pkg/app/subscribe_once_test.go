package app

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
)

type fakeOnceGNMIServer struct {
	gnmi.UnimplementedGNMIServer
	responses []*gnmi.SubscribeResponse
	holdOpen  bool
}

func (s *fakeOnceGNMIServer) Subscribe(stream gnmi.GNMI_SubscribeServer) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	for _, rsp := range s.responses {
		if err := stream.Send(rsp); err != nil {
			return err
		}
	}
	if s.holdOpen {
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	return nil
}

func startFakeGNMIServer(t *testing.T, srv *fakeOnceGNMIServer) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	gnmi.RegisterGNMIServer(gs, srv)
	go func() {
		_ = gs.Serve(lis)
	}()
	t.Cleanup(func() {
		gs.Stop()
		_ = lis.Close()
	})
	return lis.Addr().String()
}

type recordedWrite struct {
	rsp    *gnmi.SubscribeResponse
	meta   outputs.Meta
	events []*formatters.EventMsg
}

type recordingOutput struct {
	mu     sync.Mutex
	writes []recordedWrite
	notify chan struct{}
}

func newRecordingOutput() *recordingOutput {
	return &recordingOutput{
		notify: make(chan struct{}, 16),
	}
}

func (o *recordingOutput) Init(context.Context, string, map[string]any, ...outputs.Option) error {
	return nil
}
func (o *recordingOutput) Validate(map[string]any) error                    { return nil }
func (o *recordingOutput) Update(context.Context, map[string]any) error     { return nil }
func (o *recordingOutput) UpdateProcessor(string, map[string]any) error     { return nil }
func (o *recordingOutput) WriteEvent(context.Context, *formatters.EventMsg) {}
func (o *recordingOutput) Close() error                                     { return nil }
func (o *recordingOutput) String() string                                   { return "recording" }

func (o *recordingOutput) Write(_ context.Context, msg proto.Message, meta outputs.Meta) {
	subRsp, ok := msg.(*gnmi.SubscribeResponse)
	if !ok {
		return
	}
	metaCopy := make(outputs.Meta, len(meta))
	for k, v := range meta {
		metaCopy[k] = v
	}
	evs, _ := formatters.ResponseToEventMsgs(meta["subscription-name"], subRsp, meta)
	o.mu.Lock()
	o.writes = append(o.writes, recordedWrite{
		rsp:    subRsp,
		meta:   metaCopy,
		events: evs,
	})
	o.mu.Unlock()
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

func (o *recordingOutput) allEvents() []*formatters.EventMsg {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []*formatters.EventMsg
	for _, w := range o.writes {
		out = append(out, w.events...)
	}
	return out
}

func sampleInterfaceCounterResponse() *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{
			Update: &gnmi.Notification{
				Timestamp: 1793879579953526673,
				Update: []*gnmi.Update{
					{
						Path: &gnmi.Path{
							Elem: []*gnmi.PathElem{
								{Name: "interfaces"},
								{Name: "interface", Key: map[string]string{"name": "em2"}},
								{Name: "state"},
								{Name: "counters"},
								{Name: "in-octets"},
							},
						},
						Val: &gnmi.TypedValue{
							Value: &gnmi.TypedValue_UintVal{UintVal: 24755377351},
						},
					},
				},
			},
		},
	}
}

func sampleSyncResponse() *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_SyncResponse{SyncResponse: true},
	}
}

func TestTargetSubscribeOnceIncludesEventTags(t *testing.T) {
	addr := startFakeGNMIServer(t, &fakeOnceGNMIServer{
		responses: []*gnmi.SubscribeResponse{
			sampleInterfaceCounterResponse(),
			sampleSyncResponse(),
		},
	})

	a := New()
	defer a.Cfn()
	a.Config.Format = "event"
	a.Config.Encoding = "proto"
	a.Config.Subscriptions = map[string]*types.SubscriptionConfig{
		"sub_interface": {
			Name:   "sub_interface",
			Mode:   "once",
			Paths:  []string{"/interfaces/interface[name=em2]/state/counters"},
			Target: "dut-target",
		},
	}

	out := newRecordingOutput()
	a.Outputs["rec"] = out

	insecureFlag := true
	tc := &types.TargetConfig{
		Name:       "192.0.2.1",
		Address:    addr,
		Insecure:   &insecureFlag,
		Timeout:    5 * time.Second,
		RetryTimer: 50 * time.Millisecond,
		EventTags: map[string]string{
			"city": "site-a",
			"role": "router",
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := a.TargetSubscribeOnce(ctx, tc); err != nil {
		t.Fatalf("TargetSubscribeOnce failed: %v", err)
	}

	events := out.allEvents()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	ev := events[0]
	if ev.Name != "sub_interface" {
		t.Fatalf("event name = %q, want %q", ev.Name, "sub_interface")
	}

	wantTags := map[string]string{
		"city":                "site-a",
		"role":                "router",
		"interface_name":      "em2",
		"source":              "192.0.2.1",
		"subscription-name":   "sub_interface",
		"subscription-target": "dut-target",
	}
	if len(ev.Tags) != len(wantTags) {
		t.Fatalf("event tags = %v, want %v", ev.Tags, wantTags)
	}
	for k, want := range wantTags {
		if got := ev.Tags[k]; got != want {
			t.Errorf("tag %q = %q, want %q", k, got, want)
		}
	}
}

func TestTargetSubscribeOnceNilAndEmptyEventTags(t *testing.T) {
	cases := []struct {
		name      string
		eventTags map[string]string
	}{
		{name: "nil", eventTags: nil},
		{name: "empty", eventTags: map[string]string{}},
	}

	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			addr := startFakeGNMIServer(t, &fakeOnceGNMIServer{
				responses: []*gnmi.SubscribeResponse{
					sampleInterfaceCounterResponse(),
					sampleSyncResponse(),
				},
			})

			a := New()
			defer a.Cfn()
			a.Config.Format = "event"
			a.Config.Encoding = "proto"
			a.Config.Subscriptions = map[string]*types.SubscriptionConfig{
				"sub_interface": {
					Name:  "sub_interface",
					Mode:  "once",
					Paths: []string{"/interfaces/interface[name=em2]/state/counters"},
				},
			}

			out := newRecordingOutput()
			a.Outputs["rec"] = out

			insecureFlag := true
			tc := &types.TargetConfig{
				Name:       "192.0.2.1",
				Address:    addr,
				Insecure:   &insecureFlag,
				Timeout:    5 * time.Second,
				RetryTimer: 50 * time.Millisecond,
				EventTags:  tcCase.eventTags,
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			if err := a.TargetSubscribeOnce(ctx, tc); err != nil {
				t.Fatalf("TargetSubscribeOnce failed: %v", err)
			}

			events := out.allEvents()
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			wantTags := map[string]string{
				"interface_name":    "em2",
				"source":            "192.0.2.1",
				"subscription-name": "sub_interface",
			}
			if len(events[0].Tags) != len(wantTags) {
				t.Fatalf("event tags = %v, want %v", events[0].Tags, wantTags)
			}
			for k, want := range wantTags {
				if got := events[0].Tags[k]; got != want {
					t.Errorf("tag %q = %q, want %q", k, got, want)
				}
			}
		})
	}
}

func TestStartTargetsManagerStreamMatchesOnceEventTags(t *testing.T) {
	addr := startFakeGNMIServer(t, &fakeOnceGNMIServer{
		responses: []*gnmi.SubscribeResponse{
			sampleInterfaceCounterResponse(),
			sampleSyncResponse(),
		},
		holdOpen: true,
	})

	a := New()
	defer a.Cfn()
	a.Config.Format = "event"
	a.Config.Encoding = "proto"
	a.Config.Subscriptions = map[string]*types.SubscriptionConfig{
		"sub_interface": {
			Name:   "sub_interface",
			Mode:   "stream",
			Paths:  []string{"/interfaces/interface[name=em2]/state/counters"},
			Target: "dut-target",
		},
	}

	out := newRecordingOutput()
	a.Outputs["rec"] = out

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mgrDone := make(chan struct{})
	go func() {
		defer close(mgrDone)
		a.StartTargetsManager(ctx)
	}()

	insecureFlag := true
	tc := &types.TargetConfig{
		Name:       "192.0.2.1",
		Address:    addr,
		Insecure:   &insecureFlag,
		Timeout:    5 * time.Second,
		RetryTimer: 50 * time.Millisecond,
		EventTags: map[string]string{
			"city": "site-a",
			"role": "router",
		},
	}

	a.TargetSubscribeStream(ctx, tc)

	deadline := time.After(5 * time.Second)
	for len(out.allEvents()) == 0 {
		select {
		case <-out.notify:
		case <-deadline:
			t.Fatal("timed out waiting for stream event")
		}
	}

	cancel()
	close(a.targetsChan)
	<-mgrDone

	events := out.allEvents()
	if len(events) < 1 {
		t.Fatalf("got %d events, want at least 1", len(events))
	}
	wantTags := map[string]string{
		"city":                "site-a",
		"role":                "router",
		"interface_name":      "em2",
		"source":              "192.0.2.1",
		"subscription-name":   "sub_interface",
		"subscription-target": "dut-target",
	}
	for k, want := range wantTags {
		if got := events[0].Tags[k]; got != want {
			t.Errorf("stream tag %q = %q, want %q", k, got, want)
		}
	}
}

func TestTargetSubscribeOnceConcurrentTargetsAndOutputs(t *testing.T) {
	addr := startFakeGNMIServer(t, &fakeOnceGNMIServer{
		responses: []*gnmi.SubscribeResponse{
			sampleInterfaceCounterResponse(),
			sampleSyncResponse(),
		},
	})

	a := New()
	defer a.Cfn()
	a.Config.Format = "event"
	a.Config.Encoding = "proto"
	a.Config.Subscriptions = map[string]*types.SubscriptionConfig{
		"sub_interface": {
			Name:  "sub_interface",
			Mode:  "once",
			Paths: []string{"/interfaces/interface[name=em2]/state/counters"},
		},
	}

	out1 := newRecordingOutput()
	out2 := newRecordingOutput()
	a.Outputs["rec1"] = out1
	a.Outputs["rec2"] = out2

	insecureFlag := true
	targets := []*types.TargetConfig{
		{
			Name:       "router-a",
			Address:    addr,
			Insecure:   &insecureFlag,
			Timeout:    5 * time.Second,
			RetryTimer: 50 * time.Millisecond,
			EventTags:  map[string]string{"city": "site-a", "role": "edge"},
		},
		{
			Name:       "router-b",
			Address:    addr,
			Insecure:   &insecureFlag,
			Timeout:    5 * time.Second,
			RetryTimer: 50 * time.Millisecond,
			EventTags:  map[string]string{"city": "site-b", "role": "core"},
		},
		{
			Name:       "router-c",
			Address:    addr,
			Insecure:   &insecureFlag,
			Timeout:    5 * time.Second,
			RetryTimer: 50 * time.Millisecond,
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, len(targets))
	for _, tc := range targets {
		wg.Add(1)
		go func(tc *types.TargetConfig) {
			defer wg.Done()
			if err := a.TargetSubscribeOnce(ctx, tc); err != nil {
				errCh <- err
			}
		}(tc)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("TargetSubscribeOnce failed: %v", err)
	}

	for name, out := range map[string]*recordingOutput{"rec1": out1, "rec2": out2} {
		events := out.allEvents()
		if len(events) != len(targets) {
			t.Fatalf("output %s got %d events, want %d", name, len(events), len(targets))
		}
		bySource := make(map[string]*formatters.EventMsg, len(events))
		for _, ev := range events {
			bySource[ev.Tags["source"]] = ev
		}
		if got := bySource["router-a"].Tags["city"]; got != "site-a" {
			t.Errorf("%s router-a city = %q, want site-a", name, got)
		}
		if got := bySource["router-b"].Tags["city"]; got != "site-b" {
			t.Errorf("%s router-b city = %q, want site-b", name, got)
		}
		if _, ok := bySource["router-c"].Tags["city"]; ok {
			t.Errorf("%s router-c unexpectedly has city tag: %v", name, bySource["router-c"].Tags)
		}
	}
}

func TestSubscriptionMetaAndPollEventMarshal(t *testing.T) {
	a := New()
	defer a.Cfn()
	a.Config.Format = "event"

	tc := &types.TargetConfig{
		Name: "192.0.2.1",
		EventTags: map[string]string{
			"city": "site-a",
			"role": "router",
		},
	}
	subCfg := &types.SubscriptionConfig{
		Name:   "sub_poll",
		Mode:   "poll",
		Target: "dut-target",
	}

	meta := a.subscriptionMeta(tc, subCfg.Name, subCfg)
	// Mutating returned meta must not affect the target config's EventTags.
	meta["extra"] = "mutated"
	if _, exists := tc.EventTags["extra"]; exists {
		t.Fatal("mutating subscriptionMeta leaked into TargetConfig.EventTags")
	}
	delete(meta, "extra")

	// Verify event-format marshaling (used by poll mode) carries event-tags.
	mo := &formatters.MarshalOptions{Format: "event"}
	b, err := mo.Marshal(sampleInterfaceCounterResponse(), meta)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	var evs []*formatters.EventMsg
	if err := json.Unmarshal(b, &evs); err != nil {
		t.Fatalf("unmarshal marshaled events: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1", len(evs))
	}
	if evs[0].Name != "sub_poll" {
		t.Fatalf("event name = %q, want %q", evs[0].Name, "sub_poll")
	}
	for k, want := range map[string]string{
		"city":                "site-a",
		"role":                "router",
		"interface_name":      "em2",
		"source":              "192.0.2.1",
		"subscription-name":   "sub_poll",
		"subscription-target": "dut-target",
	} {
		if got := evs[0].Tags[k]; got != want {
			t.Errorf("tag %q = %q, want %q", k, got, want)
		}
	}

	// Verify nil target/subscription config does not panic.
	nilMeta := a.subscriptionMeta(nil, "sub_only", nil)
	if nilMeta["subscription-name"] != "sub_only" || nilMeta["format"] != "event" {
		t.Fatalf("unexpected nil-config meta: %v", nilMeta)
	}
}
