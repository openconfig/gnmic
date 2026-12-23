package outputs

import (
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmi/proto/gnmi_ext"

	"github.com/openconfig/gnmic/pkg/formatters"
	_ "github.com/openconfig/gnmic/pkg/formatters/event_group_by"
	_ "github.com/openconfig/gnmic/pkg/formatters/event_jq"
	_ "github.com/openconfig/gnmic/pkg/formatters/event_keep"
	_ "github.com/openconfig/gnmic/pkg/formatters/event_merge"
	_ "github.com/openconfig/gnmic/pkg/formatters/event_starlark"
)

func extensionOnlyResponse() *gnmi.SubscribeResponse {
	return &gnmi.SubscribeResponse{Extension: []*gnmi_ext.Extension{{
		Ext: &gnmi_ext.Extension_ConfigSubscription{
			ConfigSubscription: &gnmi_ext.ConfigSubscription{
				Action: &gnmi_ext.ConfigSubscription_SyncDone{
					SyncDone: &gnmi_ext.ConfigSubscriptionSyncDone{ServerCommitId: "42", Done: true},
				},
			},
		},
	}}}
}

func TestMarshalSplitExtensionOnly(t *testing.T) {
	mo := &formatters.MarshalOptions{Format: "event"}
	bs, err := Marshal(extensionOnlyResponse(), map[string]string{"source": "r1"}, mo, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 {
		t.Fatalf("got %d messages, want 1", len(bs))
	}
	var ev formatters.EventMsg
	if err := json.Unmarshal(bs[0], &ev); err != nil {
		t.Fatal(err)
	}
	if len(ev.Extensions) != 1 || ev.Tags["source"] != "r1" {
		t.Fatalf("unexpected event: %s", bs[0])
	}
}

// Extensions must survive the processors that rebuild, merge or drop events.
func TestExtensionsThroughProcessors(t *testing.T) {
	tests := map[string]struct {
		typ string
		cfg map[string]any
	}{
		"group by":          {typ: "event-group-by", cfg: map[string]any{"tags": []string{"source"}}},
		"merge":             {typ: "event-merge", cfg: map[string]any{"always": true}},
		"keep":              {typ: "event-keep", cfg: map[string]any{"tag-names": []string{"^none$"}}},
		"jq":                {typ: "event-jq", cfg: map[string]any{"expression": "."}},
		"starlark copy":     {typ: "event-starlark", cfg: map[string]any{"source": "def apply(*evs):\n  return [copy_event(e) for e in evs]\n"}},
		"starlark read ext": {typ: "event-starlark", cfg: map[string]any{"source": "def apply(*evs):\n  return [e for e in evs if e.extensions[0][\"config_subscription\"][\"sync_done\"][\"done\"]]\n"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			p := formatters.EventProcessors[tc.typ]()
			if err := p.Init(tc.cfg, formatters.WithLogger(slog.New(slog.DiscardHandler))); err != nil {
				t.Fatal(err)
			}
			evs, err := new(formatters.MarshalOptions).SubscribeResponseToEventMsgs("cfg", extensionOnlyResponse(), map[string]string{"source": "r1"}, p)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 1 || len(evs[0].Extensions) != 1 {
				t.Fatalf("extensions lost: %v", evs)
			}
		})
	}
}
