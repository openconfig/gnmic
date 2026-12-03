// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	notApplicable = "NA"
)

// SubscriptionConfig //
type SubscriptionConfig struct {
	Name                string                `mapstructure:"name,omitempty" json:"name,omitempty"`
	Models              []string              `mapstructure:"models,omitempty" json:"models,omitempty"`
	Prefix              string                `mapstructure:"prefix,omitempty" json:"prefix,omitempty"`
	Target              string                `mapstructure:"target,omitempty" json:"target,omitempty"`
	SetTarget           bool                  `mapstructure:"set-target,omitempty" json:"set-target,omitempty"`
	Paths               []string              `mapstructure:"paths,omitempty" json:"paths,omitempty"`
	Mode                string                `mapstructure:"mode,omitempty" json:"mode,omitempty"`
	StreamMode          string                `mapstructure:"stream-mode,omitempty" json:"stream-mode,omitempty"`
	Encoding            *string               `mapstructure:"encoding,omitempty" json:"encoding,omitempty"`
	Qos                 *uint32               `mapstructure:"qos,omitempty" json:"qos,omitempty"`
	SampleInterval      *time.Duration        `mapstructure:"sample-interval,omitempty" json:"sample-interval,omitempty"`
	HeartbeatInterval   *time.Duration        `mapstructure:"heartbeat-interval,omitempty" json:"heartbeat-interval,omitempty"`
	SuppressRedundant   bool                  `mapstructure:"suppress-redundant,omitempty" json:"suppress-redundant,omitempty"`
	UpdatesOnly         bool                  `mapstructure:"updates-only,omitempty" json:"updates-only,omitempty"`
	History             *HistoryConfig        `mapstructure:"history,omitempty" json:"history,omitempty"`
	StreamSubscriptions []*SubscriptionConfig `mapstructure:"stream-subscriptions,omitempty" json:"stream-subscriptions,omitempty"`
	Outputs             []string              `mapstructure:"outputs,omitempty" json:"outputs,omitempty"`
	Depth               uint32                `mapstructure:"depth,omitempty" json:"depth,omitempty"`
	// ExtensionTags turns fields of registered gNMI extensions found in the subscribe responses
	// of this subscription into event tags.
	ExtensionTags []*ExtensionTag `mapstructure:"extension-tags,omitempty" json:"extension-tags,omitempty"`
}

// ExtensionTag describes how to build an event tag from a field of a registered gNMI extension
// that a target attaches to its subscribe responses, for example the Juniper telemetry header
// (registered extension id 1, field 2 = the linecard the notification comes from).
//
// The extension payload is read as raw protobuf wire format, so no .proto file is needed. Only
// top level varint and string fields are supported.
type ExtensionTag struct {
	// ID of the registered extension to read.
	ID int32 `mapstructure:"id,omitempty" json:"id,omitempty"`
	// Field is the protobuf field number inside the extension payload.
	Field int32 `mapstructure:"field,omitempty" json:"field,omitempty"`
	// Type of the field: "varint" (default, rendered as a decimal number) or "string".
	Type string `mapstructure:"type,omitempty" json:"type,omitempty"`
	// Tag is the name of the event tag to add.
	Tag string `mapstructure:"tag,omitempty" json:"tag,omitempty"`
	// Default is the tag value used when the extension is present but the field is not. Protobuf
	// omits fields that hold their zero value, so for a varint this is usually "0". Without a
	// default no tag is added in that case. No tag is added when the response has no such extension.
	Default *string `mapstructure:"default,omitempty" json:"default,omitempty"`
}

const (
	ExtensionTagTypeVarint = "varint"
	ExtensionTagTypeString = "string"
)

// IsString reports whether the field is read as a string.
func (e *ExtensionTag) IsString() bool {
	return e.Type == ExtensionTagTypeString
}

// Validate checks the configuration of the extension tag.
func (e *ExtensionTag) Validate() error {
	if e.Tag == "" {
		return errors.New("extension-tags: tag name is required")
	}
	if e.ID <= 0 {
		return fmt.Errorf("extension-tags %q: id must be a positive registered extension id", e.Tag)
	}
	if e.Field <= 0 {
		return fmt.Errorf("extension-tags %q: field must be a positive protobuf field number", e.Tag)
	}
	switch e.Type {
	case "", ExtensionTagTypeVarint, ExtensionTagTypeString:
		return nil
	default:
		return fmt.Errorf("extension-tags %q: unsupported type %q, expected %q or %q",
			e.Tag, e.Type, ExtensionTagTypeVarint, ExtensionTagTypeString)
	}
}

type HistoryConfig struct {
	Snapshot time.Time `mapstructure:"snapshot,omitempty" json:"snapshot,omitempty"`
	Start    time.Time `mapstructure:"start,omitempty" json:"start,omitempty"`
	End      time.Time `mapstructure:"end,omitempty" json:"end,omitempty"`
}

// String //
func (sc *SubscriptionConfig) String() string {
	b, err := json.Marshal(sc)
	if err != nil {
		return ""
	}
	return string(b)
}

func (sc *SubscriptionConfig) PathsString() string {
	return fmt.Sprintf("- %s", strings.Join(sc.Paths, "\n- "))
}

func (sc *SubscriptionConfig) PrefixString() string {
	if sc.Prefix == "" {
		return notApplicable
	}
	return sc.Prefix
}

func (sc *SubscriptionConfig) ModeString() string {
	if strings.ToLower(sc.Mode) == "stream" {
		return fmt.Sprintf("%s/%s", strings.ToLower(sc.Mode), strings.ToLower(sc.StreamMode))
	}
	return strings.ToLower(sc.Mode)
}

func (sc *SubscriptionConfig) SampleIntervalString() string {
	if strings.ToLower(sc.Mode) == "stream" && strings.ToLower(sc.StreamMode) == "sample" {
		if sc.SampleInterval == nil {
			return "0s"
		}
		return sc.SampleInterval.String()
	}
	return notApplicable
}

func (sc *SubscriptionConfig) ModelsString() string {
	return fmt.Sprintf("- %s", strings.Join(sc.Models, "\n- "))
}

func (sc *SubscriptionConfig) QosString() string {
	if sc.Qos == nil {
		return notApplicable
	}
	return fmt.Sprintf("%d", *sc.Qos)
}

func (sc *SubscriptionConfig) HeartbeatIntervalString() string {
	if sc.HeartbeatInterval == nil {
		return "0s"
	}
	return sc.HeartbeatInterval.String()
}

func (sc *SubscriptionConfig) SuppressRedundantString() string {
	return fmt.Sprintf("%t", sc.SuppressRedundant)
}

func (sc *SubscriptionConfig) UpdatesOnlyString() string {
	return fmt.Sprintf("%t", sc.UpdatesOnly)
}
