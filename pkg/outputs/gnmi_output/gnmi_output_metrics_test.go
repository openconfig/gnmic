// SPDX-License-Identifier: Apache-2.0

package gnmi_output

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/openconfig/gnmic/pkg/outputs"
)

func TestInitEnableMetricsDoesNotPanic(t *testing.T) {
	g := &gNMIOutput{cfg: new(config)}
	reg := prometheus.NewRegistry()
	err := g.Init(context.Background(), "gnmi-metrics", map[string]any{
		"address":        "127.0.0.1:0",
		"enable-metrics": true,
	}, outputs.WithRegistry(reg))
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := g.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
