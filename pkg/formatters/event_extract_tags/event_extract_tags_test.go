// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package event_extract_tags

import (
	"reflect"
	"testing"

	"github.com/openconfig/gnmic/pkg/formatters"
)

type item struct {
	input  []*formatters.EventMsg
	output []*formatters.EventMsg
}

var testset = map[string]struct {
	processorType string
	processor     map[string]interface{}
	tests         []item
}{
	"match_value_names": {
		processorType: processorType,
		processor: map[string]interface{}{
			"debug": true,
			"value-names": []string{
				`/(?P<e1>\w+)/(?P<e2>\w+)/(?P<e3>\w+)`,
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input:  make([]*formatters.EventMsg, 0),
				output: make([]*formatters.EventMsg, 0),
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{"/elem1/elem2/elem3": 1},
						Tags:   map[string]string{"tag1": "1"},
					},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{"/elem1/elem2/elem3": 1},
						Tags: map[string]string{
							"tag1": "1",
							"e1":   "elem1",
							"e2":   "elem2",
							"e3":   "elem3",
						},
					},
				},
			},
		},
	},
	"match_value_names_partial": {
		processorType: processorType,
		processor: map[string]interface{}{
			"debug": true,
			"value-names": []string{
				`/(?P<e1>\w+)/(\w+)/(?P<e3>\w+)`,
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input:  make([]*formatters.EventMsg, 0),
				output: make([]*formatters.EventMsg, 0),
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{"/elem1/elem2/elem3": 1},
						Tags:   map[string]string{"tag1": "1"},
					},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{"/elem1/elem2/elem3": 1},
						Tags: map[string]string{
							"tag1": "1",
							"e1":   "elem1",
							"e3":   "elem3",
						},
					},
				},
			},
		},
	},
	"match_tag_names": {
		processorType: processorType,
		processor: map[string]interface{}{
			"debug": true,
			"tag-names": []string{
				`/(?P<e1>\w+)/(?P<e2>\w+)/(?P<e3>\w+)`,
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input:  make([]*formatters.EventMsg, 0),
				output: make([]*formatters.EventMsg, 0),
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"tag1":               "1",
							"/elem1/elem2/elem3": "1",
						},
					},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"/elem1/elem2/elem3": "1",
							"tag1":               "1",
							"e1":                 "elem1",
							"e2":                 "elem2",
							"e3":                 "elem3",
						},
					},
				},
			},
		},
	},
	"match_tag_names_partial": {
		processorType: processorType,
		processor: map[string]interface{}{
			"debug": true,
			"tag-names": []string{
				`/(?P<e1>\w+)/(\w+)/(?P<e3>\w+)`,
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input:  make([]*formatters.EventMsg, 0),
				output: make([]*formatters.EventMsg, 0),
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"tag1":               "1",
							"/elem1/elem2/elem3": "1",
						},
					},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"/elem1/elem2/elem3": "1",
							"tag1":               "1",
							"e1":                 "elem1",
							"e3":                 "elem3",
						},
					},
				},
			},
		},
	},
	"overwrite_false_preserves_existing_tag": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{
				`^/interfaces/interface\[name=(?P<iface>[^/]+)\]`,
			},
			"overwrite": false,
		},
		tests: []item{
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"/interfaces/interface[name=eth1]/in-octets": int64(42),
						},
						Tags: map[string]string{
							"iface": "original-eth0",
						},
					},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"/interfaces/interface[name=eth1]/in-octets": int64(42),
						},
						Tags: map[string]string{
							"iface": "original-eth0",
						},
					},
				},
			},
		},
	},
	"overwrite_true_replaces_existing_tag": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{
				`^/interfaces/interface\[name=(?P<iface>[^/]+)\]`,
			},
			"overwrite": true,
		},
		tests: []item{
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"/interfaces/interface[name=eth1]/in-octets": int64(42),
						},
						Tags: map[string]string{
							"iface": "original-eth0",
						},
					},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"/interfaces/interface[name=eth1]/in-octets": int64(42),
						},
						Tags: map[string]string{
							"iface": "eth1",
						},
					},
				},
			},
		},
	},
	"overwrite_false_unrelated_key_matches_captured_value": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{
				`^/interfaces/(?P<component>[a-z0-9]+)/in-octets$`,
			},
			"overwrite": false,
		},
		tests: []item{
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"/interfaces/eth0/in-octets": int64(42),
						},
						Tags: map[string]string{
							"eth0": "unrelated-value",
						},
					},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"/interfaces/eth0/in-octets": int64(42),
						},
						Tags: map[string]string{
							"eth0":      "unrelated-value",
							"component": "eth0",
						},
					},
				},
			},
		},
	},
}

func TestEventAddTag(t *testing.T) {
	for name, ts := range testset {
		if pi, ok := formatters.EventProcessors[ts.processorType]; ok {
			t.Log("found processor")
			p := pi()
			err := p.Init(ts.processor)
			if err != nil {
				t.Errorf("failed to initialize processors: %v", err)
				return
			}
			t.Logf("processor: %+v", p)
			for i, item := range ts.tests {
				t.Run(name, func(t *testing.T) {
					t.Logf("running test item %d", i)
					outs := p.Apply(item.input...)
					for j := range outs {
						if !reflect.DeepEqual(outs[j], item.output[j]) {
							t.Logf("failed at %s item %d, index %d, expected: %+v", name, i, j, item.output[j])
							t.Logf("failed at %s item %d, index %d,      got: %+v", name, i, j, outs[j])
							t.Fail()
						}
					}
				})
			}
		} else {
			t.Errorf("event processor %s not found", ts.processorType)
		}
	}
}
