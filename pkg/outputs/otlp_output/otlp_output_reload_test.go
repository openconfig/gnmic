// SPDX-License-Identifier: Apache-2.0

package otlp_output

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
)

func TestTwoOutputsShareMetricsRegistry(t *testing.T) {
	server, endpoint := startMockOTLPServer(t)
	defer server.Stop()

	reg := prometheus.NewRegistry()
	store := gomap.NewMemStore(store.StoreOptions[any]{})
	cfg := map[string]any{
		"endpoint":       endpoint,
		"protocol":       "grpc",
		"enable-metrics": true,
	}

	a := &otlpOutput{}
	require.NoError(t, a.Init(context.Background(), "otlp-a", cfg, outputs.WithRegistry(reg), outputs.WithConfigStore(store)))
	defer a.Close()

	b := &otlpOutput{}
	require.NoError(t, b.Init(context.Background(), "otlp-b", cfg, outputs.WithRegistry(reg), outputs.WithConfigStore(store)))
	defer b.Close()
}

func TestOTLP_UpdatePreservesName(t *testing.T) {
	server, endpoint := startMockOTLPServer(t)
	defer server.Stop()

	o := &otlpOutput{}
	cfg := map[string]any{
		"endpoint": endpoint,
		"protocol": "grpc",
	}
	require.NoError(t, o.Init(context.Background(), "stable-otlp", cfg, outputs.WithConfigStore(gomap.NewMemStore(store.StoreOptions[any]{}))))
	defer o.Close()
	require.NoError(t, o.Update(context.Background(), cfg))
	require.Equal(t, "stable-otlp", o.loadCfg().Name)
}
