// © 2026 Nokia.
//
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/config"
)

const redactedSecret = "****"

// redact returns v as the API may present it: with the target passwords and
// tokens it contains hidden, unless `expose-target-secrets` is set. Stored
// objects are shared, so a changed object is always a copy.
func (s *Server) redact(v any) any {
	if s.exposeTargetSecrets {
		return v
	}
	return redactTargetSecrets(v)
}

func redactTargetSecrets(v any) any {
	switch v := v.(type) {
	case *types.TargetConfig:
		return v.RedactedDeepCopy()
	case *config.TunnelTargetMatch:
		return redactTunnelTargetMatch(v)
	case *config.TunnelServer:
		if v == nil {
			return v
		}
		out := *v
		out.Targets = make([]*config.TunnelTargetMatch, len(v.Targets))
		for i, m := range v.Targets {
			out.Targets[i] = redactTunnelTargetMatch(m)
		}
		return &out
	case config.GlobalFlags:
		// The default credentials of every target.
		if v.Password != "" {
			v.Password = redactedSecret
		}
		if v.Token != "" {
			v.Token = redactedSecret
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, o := range v {
			out[name] = redactTargetSecrets(o)
		}
		return out
	default:
		return v
	}
}

func redactTunnelTargetMatch(m *config.TunnelTargetMatch) *config.TunnelTargetMatch {
	if m == nil {
		return nil
	}
	out := *m
	out.Config = *m.Config.RedactedDeepCopy()
	return &out
}
