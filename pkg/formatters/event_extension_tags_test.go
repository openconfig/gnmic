package formatters

import (
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmi/proto/gnmi_ext"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/utils"
)

// junosResponse is a response shaped like the Junos firewall sensor: the filter name in the prefix,
// a counter leaf below it and the Juniper telemetry header (registered extension id 1) with the
// linecard in field 2 (omitted when 0).
func junosResponse(componentID uint64, withExtension bool, extraKeys map[string]string) *gnmi.SubscribeResponse {
	counterKeys := map[string]string{"name": "Corero-Allowed"}
	for k, v := range extraKeys {
		counterKeys[k] = v
	}
	rsp := &gnmi.SubscribeResponse{
		Response: &gnmi.SubscribeResponse_Update{Update: &gnmi.Notification{
			Timestamp: 1796297538101000000,
			Prefix: &gnmi.Path{Elem: []*gnmi.PathElem{
				{Name: "junos"},
				{Name: "firewall", Key: map[string]string{"name": "CORERO-MITIGATE"}},
			}},
			Update: []*gnmi.Update{{
				Path: &gnmi.Path{Elem: []*gnmi.PathElem{
					{Name: "state"},
					{Name: "counter", Key: counterKeys},
					{Name: "packets"},
				}},
				Val: &gnmi.TypedValue{Value: &gnmi.TypedValue_UintVal{UintVal: 151445595332}},
			}},
		}},
	}
	if withExtension {
		payload := protowire.AppendTag(nil, 1, protowire.BytesType)
		payload = protowire.AppendString(payload, "router-re0")
		if componentID != 0 {
			payload = protowire.AppendTag(payload, 2, protowire.VarintType)
			payload = protowire.AppendVarint(payload, componentID)
		}
		rsp.Extension = []*gnmi_ext.Extension{{Ext: &gnmi_ext.Extension_RegisteredExt{
			RegisteredExt: &gnmi_ext.RegisteredExtension{Id: 1, Msg: payload},
		}}}
	}
	return rsp
}

func TestResponseToEventMsgsWithExtensionTags(t *testing.T) {
	zero := "0"
	rules := []*types.ExtensionTag{{ID: 1, Field: 2, Tag: "component_id", Default: &zero}}

	tests := []struct {
		name string
		rsp  *gnmi.SubscribeResponse
		want map[string]string
	}{
		{"linecard 2", junosResponse(2, true, nil), map[string]string{"component_id": "2", "firewall_name": "CORERO-MITIGATE", "counter_name": "Corero-Allowed"}},
		{"linecard 3 gets its own series", junosResponse(3, true, nil), map[string]string{"component_id": "3", "firewall_name": "CORERO-MITIGATE", "counter_name": "Corero-Allowed"}},
		{"linecard 0 is omitted on the wire and defaults to 0", junosResponse(0, true, nil), map[string]string{"component_id": "0", "firewall_name": "CORERO-MITIGATE", "counter_name": "Corero-Allowed"}},
		{"device without the extension gets no component_id", junosResponse(0, false, nil), map[string]string{"firewall_name": "CORERO-MITIGATE", "counter_name": "Corero-Allowed"}},
		{"path keys are prefixed with their element name, so a key named component_id does not clash", junosResponse(2, true, map[string]string{"component_id": "from-path"}), map[string]string{"component_id": "2", "counter_component_id": "from-path"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := map[string]string{"source": "router1:32767", "subscription-name": "firewall_subscription"}
			for k, v := range utils.ExtensionTags(tt.rsp.GetExtension(), rules) {
				meta[k] = v
			}
			evs, err := ResponseToEventMsgs("firewall_subscription", tt.rsp, meta)
			if err != nil {
				t.Fatalf("ResponseToEventMsgs() error = %v", err)
			}
			if len(evs) != 1 {
				t.Fatalf("got %d events, want 1", len(evs))
			}
			for k, want := range tt.want {
				if got := evs[0].Tags[k]; got != want {
					t.Errorf("tag %q = %q, want %q (tags: %v)", k, got, want, evs[0].Tags)
				}
			}
			if _, ok := tt.want["component_id"]; !ok {
				if _, has := evs[0].Tags["component_id"]; has {
					t.Errorf("unexpected component_id tag: %v", evs[0].Tags)
				}
			}
		})
	}
}
