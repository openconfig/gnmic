package apiserver

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/mitchellh/mapstructure"
	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/config"
	zstore "github.com/zestor-dev/zestor/store"
)

// ConfigApplyRequest replaces the collector's static configuration. Omitted
// resources are deleted, except for targets managed by the tunnel server.
type ConfigApplyRequest struct {
	Targets             map[string]*types.TargetConfig       `json:"targets,omitempty" mapstructure:"targets"`
	Subscriptions       map[string]*types.SubscriptionConfig `json:"subscriptions,omitempty" mapstructure:"subscriptions"`
	Outputs             map[string]map[string]any            `json:"outputs,omitempty" mapstructure:"outputs"`
	Inputs              map[string]map[string]any            `json:"inputs,omitempty" mapstructure:"inputs"`
	Processors          map[string]map[string]any            `json:"processors,omitempty" mapstructure:"processors"`
	TunnelTargetMatches map[string]*config.TunnelTargetMatch `json:"tunnel-target-matches,omitempty" mapstructure:"tunnel-target-matches"`
}

func (s *Server) handleConfigApply(w http.ResponseWriter, r *http.Request) {
	var reader io.Reader = r.Body
	// if content is gzip, decompress it
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(APIErrors{Errors: []string{"gzip error: " + err.Error()}})
			return
		}
		defer gz.Close()
		reader = gz
	}
	req, err := decodeRequest(reader)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{"decode error: " + err.Error()}})
		return
	}

	err = validateApplyRequest(req)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{"validate error: " + err.Error()}})
		return
	}
	if err := s.applyConfig(r.Context(), req); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(APIErrors{Errors: []string{err.Error()}})
		return
	}
	w.WriteHeader(http.StatusOK)
}

// The empty object is a reset. Check the envelope before decoding resources so
// that omitted, misspelled, repeated and null sections remain distinguishable.
func decodeRequest(reader io.Reader) (*ConfigApplyRequest, error) {
	dec := json.NewDecoder(reader)
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, errors.New("expected a configuration object")
	}
	sections := make(map[string]any)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		kind := token.(string)
		if _, exists := sections[kind]; exists {
			return nil, fmt.Errorf("duplicate section %q", kind)
		}
		var entries map[string]map[string]any
		if err := dec.Decode(&entries); err != nil {
			return nil, fmt.Errorf("%s: %w", kind, err)
		}
		if entries == nil {
			return nil, fmt.Errorf("%s must be an object", kind)
		}
		for name, cfg := range entries {
			if strings.TrimSpace(name) == "" || cfg == nil {
				return nil, fmt.Errorf("%s: expected a named configuration object, got %q", kind, name)
			}
		}
		sections[kind] = entries
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	// Read to EOF to catch trailing data and verify the gzip trailer.
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("expected exactly one configuration object")
	} else if err != io.EOF {
		return nil, err
	}
	req := new(ConfigApplyRequest)
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook:  mapstructure.StringToTimeDurationHookFunc(),
		ErrorUnused: true,
		MatchName:   func(key, field string) bool { return key == field },
		Result:      req,
	})
	if err != nil {
		return nil, err
	}
	if err := decoder.Decode(sections); err != nil {
		return nil, err
	}
	return req, nil
}

// A nil value represents an absent key. The decoder rejects null resources.
type configChange struct {
	kind, name    string
	before, after any
}

var errChangedConcurrently = errors.New("configuration changed concurrently")

func (c configChange) write(ctx context.Context, store zstore.ReadWriter[any]) error {
	// Discovery can change a target outside the HTTP API. Check both the
	// forward and rollback paths before replacing a newer value.
	if c.before != nil && c.after != nil {
		// Compare and set under the store's lock.
		_, err := store.SetFn(ctx, c.kind, c.name, func(current any) (any, error) {
			if !reflect.DeepEqual(current, c.before) {
				return nil, errChangedConcurrently
			}
			return c.after, nil
		})
		if errors.Is(err, zstore.ErrKeyNotFound) {
			return errChangedConcurrently
		}
		return err
	}
	// The store has no conditional create or delete, so a change landing
	// between this check and the write goes undetected.
	current, exists, err := store.Get(ctx, c.kind, c.name)
	if err != nil {
		return err
	}
	if exists != (c.before != nil) || !reflect.DeepEqual(current, c.before) {
		return errChangedConcurrently
	}
	if c.after == nil {
		_, _, err = store.Delete(ctx, c.kind, c.name)
	} else {
		_, err = store.Set(ctx, c.kind, c.name, c.after)
	}
	return err
}

type applyPlan struct {
	writes, deletions []configChange
}

func planSection[T any](plan *applyPlan, kind string, old map[string]any, desired map[string]T) {
	for name, cfg := range desired {
		if !reflect.DeepEqual(old[name], cfg) {
			plan.writes = append(plan.writes, configChange{kind, name, old[name], cfg})
		}
	}
	for name, cfg := range old {
		if _, keep := desired[name]; keep {
			continue
		}
		if tc, ok := cfg.(*types.TargetConfig); ok && tc != nil && tc.TunnelTargetType != "" {
			continue
		}
		plan.deletions = append(plan.deletions, configChange{kind, name, cfg, nil})
	}
}

func (s *Server) applyConfig(ctx context.Context, req *ConfigApplyRequest) error {
	s.applyLock.Lock()
	defer s.applyLock.Unlock()
	store := s.store.Config
	old, err := store.GetAll(ctx)
	if err != nil {
		return fmt.Errorf("read current configuration: %w", err)
	}
	// Install dependencies first. Remove obsolete dependents before their
	// dependencies, and only after every replacement has been written.
	var plan applyPlan
	planSection(&plan, "processors", old["processors"], req.Processors)
	planSection(&plan, "outputs", old["outputs"], req.Outputs)
	planSection(&plan, "subscriptions", old["subscriptions"], req.Subscriptions)
	planSection(&plan, "targets", old["targets"], req.Targets)
	planSection(&plan, "inputs", old["inputs"], req.Inputs)
	planSection(&plan, tunnelTargetMatchesPath, old[tunnelTargetMatchesPath], req.TunnelTargetMatches)
	slices.Reverse(plan.deletions)
	changes := append(plan.writes, plan.deletions...)
	for i, c := range changes {
		if err := c.write(ctx, store); err != nil {
			result := fmt.Errorf("apply %s %q: %w", c.kind, c.name, err)
			// The store has no transaction primitive. Undo successful changes
			// in reverse order and report every conflict or restoration error.
			// The rollback must not be cut short by a cancelled request, or a
			// client that disconnects mid-apply leaves the config half applied.
			rollbackCtx := context.WithoutCancel(ctx)
			for _, done := range slices.Backward(changes[:i]) {
				done.before, done.after = done.after, done.before
				if err := done.write(rollbackCtx, store); err != nil {
					result = errors.Join(result, fmt.Errorf("rollback %s %q: %w", done.kind, done.name, err))
				}
			}
			return result
		}
	}
	return nil
}
