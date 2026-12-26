package env

import (
	"reflect"
	"testing"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/cache"
	"github.com/openconfig/gnmic/pkg/config"
)

func TestExpandGNMIServerEnv(t *testing.T) {
	t.Setenv("X", "val")
	ExpandGNMIServerEnv(&config.GNMIServer{}) // optional sections may be nil
	cfg := &config.GNMIServer{
		Address: "$X",
		TLS:     &types.TLSConfig{CaFile: "$X", CertFile: "$X", KeyFile: "$X", ClientAuth: "$X"},
		Cache:   &cache.Config{Address: "$X", Username: "$X", Password: "${X}"},
	}
	ExpandGNMIServerEnv(cfg)
	for name, got := range map[string]string{
		"address": cfg.Address, "ca": cfg.TLS.CaFile, "cert": cfg.TLS.CertFile, "key": cfg.TLS.KeyFile,
		"client-auth": cfg.TLS.ClientAuth, "cache address": cfg.Cache.Address,
		"cache username": cfg.Cache.Username, "cache password": cfg.Cache.Password,
	} {
		if got != "val" {
			t.Errorf("%s = %q", name, got)
		}
	}
}

func TestExpandMapEnv_nested(t *testing.T) {
	t.Setenv("X", "val")
	m := map[string]any{
		"n": 1,
		"l": []any{"$X", 2, map[string]any{"a": "$X"}, []any{"$X", map[string]any{"b": "$X"}, []any{"$X"}}},
	}
	expandMapEnv(m)
	want := map[string]any{
		"n": 1,
		"l": []any{"val", 2, map[string]any{"a": "val"}, []any{"val", map[string]any{"b": "val"}, []any{"val"}}},
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("got %v, want %v", m, want)
	}
}
