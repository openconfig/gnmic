// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/inputs"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/openconfig/gnmic/pkg/utils"
)

// Validate references against the full replacement, including forward
// references. An existing resource omitted from the request will be removed.
func validateApplyRequest(req *ConfigApplyRequest) error {
	if len(req.Targets) > 0 && len(req.Subscriptions) == 0 {
		return errors.New("if targets are provided, at least one subscription is required")
	}
	if len(req.TunnelTargetMatches) > 0 && len(req.Subscriptions) == 0 {
		return errors.New("if tunnel-target-matches are provided, at least one subscription is required")
	}
	if len(req.Inputs) > 0 && len(req.Outputs) == 0 {
		return errors.New("if inputs are provided, at least one output is required")
	}
	for name, sub := range req.Subscriptions {
		if sub == nil || (sub.Name != "" && sub.Name != name) {
			return fmt.Errorf("invalid subscription %q or mismatched name", name)
		}
		sub.Name = name
		for _, child := range sub.StreamSubscriptions {
			if child == nil {
				return fmt.Errorf("subscription %q: null stream subscription", name)
			}
			if err := checkReferences("output", child.Outputs, req.Outputs); err != nil {
				return fmt.Errorf("subscription %q: %w", name, err)
			}
		}
		if err := utils.ValidateSubscriptionConfig(sub); err != nil {
			return err
		}
		if err := checkReferences("output", sub.Outputs, req.Outputs); err != nil {
			return fmt.Errorf("subscription %q: %w", name, err)
		}
	}
	for name, tc := range req.Targets {
		if tc == nil || (tc.Name != "" && tc.Name != name) {
			return fmt.Errorf("invalid target %q or mismatched name", name)
		}
		tc.Name = name
		if strings.TrimSpace(tc.Address) == "" {
			return fmt.Errorf("target %q: address is required", name)
		}
		if err := req.checkTargetReferences(tc); err != nil {
			return fmt.Errorf("target %q: %w", name, err)
		}
	}
	for name, rule := range req.TunnelTargetMatches {
		if rule == nil {
			return fmt.Errorf("invalid tunnel target match %q", name)
		}
		for _, pattern := range []string{rule.ID, rule.Type} {
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("tunnel target match %q: %w", name, err)
			}
		}
		if err := req.checkTargetReferences(&rule.Config); err != nil {
			return fmt.Errorf("tunnel target match %q: %w", name, err)
		}
	}
	// Processors have no side-effect-free Validate method. Never start
	// actions or plugins just to validate a request.
	for name, cfg := range req.Processors {
		if len(cfg) != 1 {
			return fmt.Errorf("processor %q: expected exactly one processor type", name)
		}
		for typ, settings := range cfg {
			if formatters.EventProcessors[typ] == nil {
				return fmt.Errorf("processor %q: unknown type %q", name, typ)
			}
			if _, ok := settings.(map[string]any); !ok {
				return fmt.Errorf("processor %q: expected a settings object", name)
			}
		}
	}
	for name, cfg := range req.Outputs {
		if err := req.validateAdapter("output", name, cfg); err != nil {
			return fmt.Errorf("output %q: %w", name, err)
		}
	}
	for name, cfg := range req.Inputs {
		if err := req.validateAdapter("input", name, cfg); err != nil {
			return fmt.Errorf("input %q: %w", name, err)
		}
	}
	return nil
}

func (req *ConfigApplyRequest) checkTargetReferences(tc *types.TargetConfig) error {
	if err := checkReferences("subscription", tc.Subscriptions, req.Subscriptions); err != nil {
		return err
	}
	return checkReferences("output", tc.Outputs, req.Outputs)
}

func checkReferences[T any](kind string, names []string, available map[string]T) error {
	for _, name := range names {
		if _, ok := available[name]; !ok {
			return fmt.Errorf("%s %q not found", kind, name)
		}
	}
	return nil
}

func (req *ConfigApplyRequest) validateAdapter(kind, name string, cfg map[string]any) error {
	if n, ok := cfg["name"]; ok && n != name {
		return errors.New("name must match the map key")
	}
	// JSON arrays in adapter settings decode to []any.
	var refs struct {
		Processors []string `mapstructure:"event-processors"`
		Outputs    []string `mapstructure:"outputs"`
	}
	if err := outputs.DecodeConfig(cfg, &refs); err != nil {
		return err
	}
	if err := checkReferences("processor", refs.Processors, req.Processors); err != nil {
		return err
	}
	typ, _ := cfg["type"].(string)
	if kind == "input" {
		if err := checkReferences("output", refs.Outputs, req.Outputs); err != nil {
			return err
		}
		factory := inputs.Inputs[typ]
		if factory == nil {
			return fmt.Errorf("unknown input type %q", typ)
		}
		return factory().Validate(cfg)
	}
	factory := outputs.Outputs[typ]
	if factory == nil {
		return fmt.Errorf("unknown output type %q", typ)
	}
	return factory().Validate(cfg)
}
