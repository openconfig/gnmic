// SPDX-License-Identifier: Apache-2.0

package prometheus_output

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openconfig/gnmic/pkg/formatters"
	_ "github.com/openconfig/gnmic/pkg/formatters/event_jq"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/zestor-dev/zestor/store"
	"github.com/zestor-dev/zestor/store/gomap"
	"gopkg.in/yaml.v2"
)

func TestDocumentedInterfaceStats(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/user_guide/outputs/prometheus_output.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(doc), "### Export interface statistics from a JSON array\n")
	if !found {
		t.Fatal("missing interface statistics example")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	block := func(lang string) []byte {
		t.Helper()
		_, rest, found := strings.Cut(section, "```"+lang+"\n")
		body, _, closed := strings.Cut(rest, "\n```")
		if !found || !closed {
			t.Fatalf("missing %s example block", lang)
		}
		return []byte(body)
	}

	var event formatters.EventMsg
	if err := json.Unmarshal(block("json"), &event); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Outputs    map[string]map[string]any
		Processors map[string]map[string]any
	}
	if err := yaml.Unmarshal(block("yaml"), &cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st := gomap.NewMemStore(store.StoreOptions[any]{})
	for name, proc := range cfg.Processors {
		if _, err := st.Set(ctx, "processors", name, proc); err != nil {
			t.Fatal(err)
		}
	}
	output := cfg.Outputs["my_prom_exporter"]
	if output == nil {
		t.Fatal("missing my_prom_exporter")
	}
	output["listen"] = "127.0.0.1:0"
	p := &prometheusOutput{}
	if err := p.Init(ctx, "my_prom_exporter", output, outputs.WithConfigStore(st)); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	procs := p.dynCfg.Load().evps
	if len(procs) != 1 {
		t.Fatalf("got %d processors, want 1", len(procs))
	}
	events := procs[0].Apply(&event)
	if len(events) != 1 {
		t.Fatalf("got %d processed events, want 1", len(events))
	}
	got := events[0]
	if got.Timestamp != event.Timestamp || !maps.Equal(got.Tags, event.Tags) {
		t.Fatalf("unexpected processed metadata: %+v", got)
	}
	const path = "/Ifmgr/Statistics/Interface"
	if _, ok := got.Values[path]; ok {
		t.Fatal("processed event still contains the interface array")
	}
	zero, err := json.Marshal(got.Values[path+"/InErrors"])
	if err != nil || string(zero) != "0" {
		t.Fatalf("expected numeric zero for InErrors, got %s (%v)", zero, err)
	}

	p.WriteEvent(ctx, &event)
	url := "http://" + p.listener.Addr().String() + "/metrics"
	want := map[string]float64{"InPkts": 893957015, "InOctets": 86628066417, "InRate": 2332}
	for deadline := time.Now().Add(3 * time.Second); ; {
		status, body, err := scrape(url)
		if err != nil || status != 200 {
			t.Fatalf("scrape returned %d (%v)", status, err)
		}
		matched := 0
		for name, value := range want {
			sample := "h3c_Ifmgr_Statistics_Interface_" + name + `{Interface_Name="GigabitEthernet1/0/48",source="h3c_switch",subscription_name="if_stats"} `
			for _, line := range strings.Split(body, "\n") {
				if raw, ok := strings.CutPrefix(line, sample); ok {
					if got, err := strconv.ParseFloat(raw, 64); err == nil && got == value {
						matched++
					}
				}
			}
		}
		if matched == len(want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing expected samples in scrape:\n%s", body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
