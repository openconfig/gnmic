package config

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/openconfig/gnmic/pkg/api/types"
)

func loadSubscriptions(t *testing.T, yaml string) (map[string]*types.SubscriptionConfig, error) {
	t.Helper()
	cfg := New()
	cfg.FileConfig.SetConfigType("yaml")
	if err := cfg.FileConfig.ReadConfig(bytes.NewBufferString(yaml)); err != nil {
		t.Fatalf("failed reading config: %v", err)
	}
	if err := cfg.FileConfig.Unmarshal(cfg); err != nil {
		t.Fatalf("failed fileConfig.Unmarshal: %v", err)
	}
	return cfg.GetSubscriptions(nil)
}

func TestSubscriptionExtensionTagsFromConfig(t *testing.T) {
	zero := "0"
	outs, err := loadSubscriptions(t, `
subscriptions:
  firewall_subscription:
    mode: stream
    extension-tags:
      - id: 1
        field: 2
        tag: component_id
        default: "0"
      - id: 1
        field: 7
        type: string
        tag: component
    stream-subscriptions:
      - paths:
          - /junos/system/linecard/firewall
        sample-interval: 10s
        stream-mode: sample
  other_subscription:
    mode: stream
    stream-subscriptions:
      - paths:
          - /interfaces
        sample-interval: 10s
        stream-mode: sample
`)
	if err != nil {
		t.Fatalf("GetSubscriptions() error = %v", err)
	}
	want := []*types.ExtensionTag{
		{ID: 1, Field: 2, Tag: "component_id", Default: &zero},
		{ID: 1, Field: 7, Type: "string", Tag: "component"},
	}
	if got := outs["firewall_subscription"].ExtensionTags; !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtensionTags = %+v, want %+v", got, want)
	}
	if got := outs["other_subscription"].ExtensionTags; len(got) != 0 {
		t.Fatalf("a subscription without extension-tags must not get any, got %+v", got)
	}
}

func TestSubscriptionExtensionTagsInvalid(t *testing.T) {
	tests := []struct {
		name string
		tags string
	}{
		{"unknown type", "- {id: 1, field: 2, type: bytes, tag: c}"},
		{"missing tag name", "- {id: 1, field: 2}"},
		{"missing id", "- {field: 2, tag: c}"},
		{"missing field", "- {id: 1, tag: c}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadSubscriptions(t, `
subscriptions:
  sub1:
    paths:
      - /valid/path
    extension-tags:
      `+tt.tags+`
`)
			if err == nil {
				t.Fatalf("expected an error for %q", tt.tags)
			}
		})
	}
}
