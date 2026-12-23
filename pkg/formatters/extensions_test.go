package formatters

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmi/proto/gnmi_ext"
)

func syncDoneExtension() []*gnmi_ext.Extension {
	return []*gnmi_ext.Extension{{
		Ext: &gnmi_ext.Extension_ConfigSubscription{
			ConfigSubscription: &gnmi_ext.ConfigSubscription{
				Action: &gnmi_ext.ConfigSubscription_SyncDone{
					SyncDone: &gnmi_ext.ConfigSubscriptionSyncDone{
						CommitConfirmId: "cc-1",
						ServerCommitId:  "42",
						Done:            true,
					},
				},
			},
		},
	}}
}

func syncDoneDecoded() []any {
	return []any{map[string]any{
		"config_subscription": map[string]any{
			"sync_done": map[string]any{
				"commit_confirm_id": "cc-1",
				"server_commit_id":  "42",
				"done":              true,
			},
		},
	}}
}

func nameUpdateResponse(exts []*gnmi_ext.Extension) *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{Update: &gnmi.Notification{
			Timestamp: 100,
			Update: []*gnmi.Update{{
				Path: &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "name"}}},
				Val:  &gnmi.TypedValue{Value: &gnmi.TypedValue_StringVal{StringVal: "r1"}},
			}},
			Delete: []*gnmi.Path{{Elem: []*gnmi.PathElem{{Name: "old"}}}},
		}},
		Extension: exts,
	}
}

func TestMarshalEventExtensions(t *testing.T) {
	meta := map[string]string{"source": "router1", "subscription-name": "cfg", "format": "event"}
	tags := map[string]string{"source": "router1", "subscription-name": "cfg"}
	tests := map[string]struct {
		rsp    *gnmi.SubscribeResponse
		want   []*EventMsg
		recvTS bool
	}{
		"extension only": {
			rsp:    &gnmi.SubscribeResponse{Extension: syncDoneExtension()},
			want:   []*EventMsg{{Name: "cfg", Tags: tags, Extensions: syncDoneDecoded()}},
			recvTS: true,
		},
		"sync response with extension": {
			rsp: &gnmi.SubscribeResponse{
				Response:  &gnmi.SubscribeResponse_SyncResponse{SyncResponse: true},
				Extension: syncDoneExtension(),
			},
			want:   []*EventMsg{{Name: "cfg", Tags: tags, Extensions: syncDoneDecoded()}},
			recvTS: true,
		},
		"empty notification with extension": {
			rsp: &gnmi.SubscribeResponse{
				Response:  &gnmi.SubscribeResponse_Update{Update: &gnmi.Notification{Timestamp: 100}},
				Extension: syncDoneExtension(),
			},
			want: []*EventMsg{{Name: "cfg", Timestamp: 100, Tags: tags, Extensions: syncDoneDecoded()}},
		},
		"update with extension": {
			rsp: nameUpdateResponse(syncDoneExtension()),
			want: []*EventMsg{
				{Name: "cfg", Timestamp: 100, Tags: tags, Values: map[string]any{"/name": "r1"}, Extensions: syncDoneDecoded()},
				{Name: "cfg", Timestamp: 100, Tags: tags, Deletes: []string{"/old"}, Extensions: syncDoneDecoded()},
			},
		},
		"update without extension": {
			rsp: nameUpdateResponse(nil),
			want: []*EventMsg{
				{Name: "cfg", Timestamp: 100, Tags: tags, Values: map[string]any{"/name": "r1"}},
				{Name: "cfg", Timestamp: 100, Tags: tags, Deletes: []string{"/old"}},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			b, err := (&MarshalOptions{Format: "event"}).Marshal(tc.rsp, meta)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			var got []*EventMsg
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatalf("invalid output %q: %v", b, err)
			}
			if tc.recvTS {
				for _, ev := range got {
					if ev.Timestamp == 0 {
						t.Error("timestamp not set")
					}
					ev.Timestamp = 0
				}
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("events diff (-want +got):\n%s", diff)
			}
		})
	}

	b, err := (&MarshalOptions{Format: "event"}).Marshal(&gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_SyncResponse{SyncResponse: true},
	}, meta)
	if err != nil || len(b) != 0 {
		t.Errorf("sync response without extension: got %q, %v, want no output", b, err)
	}
}

// Outputs that turn events into metrics must not see extension only events.
func TestResponseToEventMsgsExtensionOnly(t *testing.T) {
	evs, err := ResponseToEventMsgs("cfg", &gnmi.SubscribeResponse{Extension: syncDoneExtension()}, nil)
	if err != nil || len(evs) != 0 {
		t.Fatalf("got %v, %v, want no events", evs, err)
	}
}

func TestMarshalFlatExtensions(t *testing.T) {
	const ext = "extensions[0]/config_subscription/sync_done/commit_confirm_id: cc-1\n" +
		"extensions[0]/config_subscription/sync_done/done: true\n" +
		"extensions[0]/config_subscription/sync_done/server_commit_id: 42\n"
	tests := map[string]struct {
		rsp  *gnmi.SubscribeResponse
		want string
	}{
		"extension only":           {rsp: &gnmi.SubscribeResponse{Extension: syncDoneExtension()}, want: ext},
		"update with extension":    {rsp: nameUpdateResponse(syncDoneExtension()), want: "/name: r1\n" + ext},
		"update without extension": {rsp: nameUpdateResponse(nil), want: "/name: r1\n"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			b, err := (&MarshalOptions{Format: "flat"}).Marshal(tc.rsp, nil)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			if diff := cmp.Diff(tc.want, string(b)); diff != "" {
				t.Errorf("output diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEventMapExtensions(t *testing.T) {
	want := &EventMsg{Name: "cfg", Timestamp: 1, Extensions: syncDoneDecoded()}
	got, err := EventFromMap(want.ToMap())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("event diff (-want +got):\n%s", diff)
	}
	if _, err := EventFromMap(map[string]any{"extensions": "x"}); err == nil {
		t.Error("expected an error for extensions that are not a list")
	}
}

func TestMergeExtensions(t *testing.T) {
	other := map[string]any{"depth": map[string]any{"level": 1.0}}
	got := MergeExtensions(syncDoneDecoded(), append(syncDoneDecoded(), other))
	if diff := cmp.Diff(append(syncDoneDecoded(), other), got); diff != "" {
		t.Errorf("extensions diff (-want +got):\n%s", diff)
	}
}

// newTestExtensionDecoder registers extension 999 as message test.Info.
func newTestExtensionDecoder(t *testing.T) *ExtensionDecoder {
	t.Helper()
	dir := t.TempDir()
	def := "syntax = \"proto3\";\npackage test;\nmessage Info { string build_id = 1; }\n"
	if err := os.WriteFile(filepath.Join(dir, "ext.proto"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := NewExtensionDecoder([]string{dir}, []string{"ext.proto"}, []string{"999:test.Info"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewExtensionDecoder([]string{dir}, []string{"ext.proto"}, []string{"999:test.Unknown"}); err == nil {
		t.Error("expected an error for an unknown message")
	}
	return d
}

func registeredExtension(id gnmi_ext.ExtensionID, msg string) []*gnmi_ext.Extension {
	return []*gnmi_ext.Extension{{Ext: &gnmi_ext.Extension_RegisteredExt{
		RegisteredExt: &gnmi_ext.RegisteredExtension{Id: id, Msg: []byte(msg)},
	}}}
}

func TestRegisteredExtensions(t *testing.T) {
	const valid = "\x0a\x02b7" // build_id: "b7"
	decoder := newTestExtensionDecoder(t)
	tests := map[string]struct {
		decoder  *ExtensionDecoder
		exts     []*gnmi_ext.Extension
		wantID   any
		wantMsg  any
		wantFlat string
		wantErr  bool
	}{
		"decoded": {
			decoder: decoder, exts: registeredExtension(999, valid),
			wantID: "EID_EXPERIMENTAL", wantMsg: map[string]any{"build_id": "b7"},
			wantFlat: "extensions[0]/registered_ext/id: EID_EXPERIMENTAL\nextensions[0]/registered_ext/msg/build_id: b7\n",
		},
		"no decoder": {
			exts:   registeredExtension(999, valid),
			wantID: "EID_EXPERIMENTAL", wantMsg: "CgJiNw==",
			wantFlat: "extensions[0]/registered_ext/id: EID_EXPERIMENTAL\nextensions[0]/registered_ext/msg: CgJiNw==\n",
		},
		"not registered": {
			decoder: decoder, exts: registeredExtension(500, valid),
			wantID: 500.0, wantMsg: "CgJiNw==",
			wantFlat: "extensions[0]/registered_ext/id: 500\nextensions[0]/registered_ext/msg: CgJiNw==\n",
		},
		"invalid payload": {
			decoder: decoder, exts: registeredExtension(999, "\x0a\x09b"),
			wantID: "EID_EXPERIMENTAL", wantMsg: "Cgli",
			wantFlat: "extensions[0]/registered_ext/id: EID_EXPERIMENTAL\nextensions[0]/registered_ext/msg: Cgli\n",
			wantErr:  true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			rsp := &gnmi.SubscribeResponse{Extension: tc.exts}
			b, err := (&MarshalOptions{Format: "event", ExtensionDecoder: tc.decoder}).Marshal(rsp, nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Marshal() error = %v, wantErr %v", err, tc.wantErr)
			}
			// the event is returned even if there is a decode error
			var got []*EventMsg
			if err := json.Unmarshal(b, &got); err != nil || len(got) != 1 {
				t.Fatalf("invalid output %q: %v", b, err)
			}
			want := []any{map[string]any{"registered_ext": map[string]any{"id": tc.wantID, "msg": tc.wantMsg}}}
			if diff := cmp.Diff(want, got[0].Extensions); diff != "" {
				t.Errorf("extensions diff (-want +got):\n%s", diff)
			}
			b, err = (&MarshalOptions{Format: "flat", ExtensionDecoder: tc.decoder}).Marshal(rsp, nil)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.wantFlat, string(b)); diff != "" {
				t.Errorf("flat diff (-want +got):\n%s", diff)
			}
		})
	}
}
