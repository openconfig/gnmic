package utils

import (
	"reflect"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi_ext"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/openconfig/gnmic/pkg/api/types"
)

// junosHeader builds a payload shaped like the Juniper telemetry header extension seen on Junos
// gNMI responses (registered extension id 1): 1=system_id, 2=component_id (omitted when 0),
// 4=sensor_name, 7=component, 8=sequence number.
func junosHeader(componentID uint64) []byte {
	b := protowire.AppendTag(nil, 1, protowire.BytesType)
	b = protowire.AppendString(b, "router-re0")
	if componentID != 0 {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, componentID)
	}
	b = protowire.AppendTag(b, 4, protowire.BytesType)
	b = protowire.AppendString(b, "sensor_1004")
	b = protowire.AppendTag(b, 7, protowire.BytesType)
	b = protowire.AppendString(b, "aftd-trio")
	b = protowire.AppendTag(b, 8, protowire.VarintType)
	b = protowire.AppendVarint(b, 807)
	return b
}

func registeredExt(id int32, msg []byte) *gnmi_ext.Extension {
	return &gnmi_ext.Extension{
		Ext: &gnmi_ext.Extension_RegisteredExt{
			RegisteredExt: &gnmi_ext.RegisteredExtension{Id: gnmi_ext.ExtensionID(id), Msg: msg},
		},
	}
}

func strPtr(s string) *string { return &s }

func TestExtensionTags(t *testing.T) {
	componentID := &types.ExtensionTag{ID: 1, Field: 2, Tag: "component_id", Default: strPtr("0")}
	componentIDNoDefault := &types.ExtensionTag{ID: 1, Field: 2, Tag: "component_id"}
	component := &types.ExtensionTag{ID: 1, Field: 7, Type: "string", Tag: "component"}
	repeated := append(junosHeader(2), protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), 5)...)

	tests := []struct {
		name  string
		exts  []*gnmi_ext.Extension
		rules []*types.ExtensionTag
		want  map[string]string
	}{
		{"varint field becomes a tag", []*gnmi_ext.Extension{registeredExt(1, junosHeader(2))}, []*types.ExtensionTag{componentID}, map[string]string{"component_id": "2"}},
		{"another linecard", []*gnmi_ext.Extension{registeredExt(1, junosHeader(3))}, []*types.ExtensionTag{componentID}, map[string]string{"component_id": "3"}},
		{"field omitted (proto3 zero) uses the default", []*gnmi_ext.Extension{registeredExt(1, junosHeader(0))}, []*types.ExtensionTag{componentID}, map[string]string{"component_id": "0"}},
		{"field omitted without a default adds no tag", []*gnmi_ext.Extension{registeredExt(1, junosHeader(0))}, []*types.ExtensionTag{componentIDNoDefault}, map[string]string{}},
		{"string field", []*gnmi_ext.Extension{registeredExt(1, junosHeader(2))}, []*types.ExtensionTag{component}, map[string]string{"component": "aftd-trio"}},
		{"several rules at once", []*gnmi_ext.Extension{registeredExt(1, junosHeader(2))}, []*types.ExtensionTag{componentID, component}, map[string]string{"component_id": "2", "component": "aftd-trio"}},
		{"repeated field: last value wins", []*gnmi_ext.Extension{registeredExt(1, repeated)}, []*types.ExtensionTag{componentID}, map[string]string{"component_id": "5"}},
		{"no extensions (non-Junos device): no tag even with a default", nil, []*types.ExtensionTag{componentID}, map[string]string{}},
		{"other registered extension id is ignored", []*gnmi_ext.Extension{registeredExt(7, junosHeader(2))}, []*types.ExtensionTag{componentID}, map[string]string{}},
		{"non-registered extension is ignored", []*gnmi_ext.Extension{{Ext: &gnmi_ext.Extension_History{History: &gnmi_ext.History{}}}}, []*types.ExtensionTag{componentID}, map[string]string{}},
		{"no rules", []*gnmi_ext.Extension{registeredExt(1, junosHeader(2))}, nil, map[string]string{}},
		{"truncated payload adds no tag and does not panic", []*gnmi_ext.Extension{registeredExt(1, junosHeader(2)[:5])}, []*types.ExtensionTag{componentID}, map[string]string{}},
		{"wire type mismatch (string field read as varint) adds no tag", []*gnmi_ext.Extension{registeredExt(1, junosHeader(2))}, []*types.ExtensionTag{{ID: 1, Field: 7, Tag: "component"}}, map[string]string{}},
		{"nil extension entry", []*gnmi_ext.Extension{nil, registeredExt(1, junosHeader(2))}, []*types.ExtensionTag{componentID}, map[string]string{"component_id": "2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtensionTags(tt.exts, tt.rules)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ExtensionTags() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExtensionTagValidate(t *testing.T) {
	tests := []struct {
		name    string
		tag     types.ExtensionTag
		wantErr bool
	}{
		{"varint default type", types.ExtensionTag{ID: 1, Field: 2, Tag: "component_id"}, false},
		{"explicit varint", types.ExtensionTag{ID: 1, Field: 2, Type: "varint", Tag: "c"}, false},
		{"string", types.ExtensionTag{ID: 1, Field: 7, Type: "string", Tag: "c"}, false},
		{"missing tag name", types.ExtensionTag{ID: 1, Field: 2}, true},
		{"zero id", types.ExtensionTag{Field: 2, Tag: "c"}, true},
		{"zero field", types.ExtensionTag{ID: 1, Tag: "c"}, true},
		{"unknown type", types.ExtensionTag{ID: 1, Field: 2, Type: "bytes", Tag: "c"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.tag.Validate(); (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
