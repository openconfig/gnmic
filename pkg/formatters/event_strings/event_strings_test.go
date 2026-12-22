// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package event_strings

import (
	"maps"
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
	"replace": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"^name$"},
			"tag-names":   []string{"^tag$"},
			"debug":       true,
			"transforms": []map[string]*transform{
				{
					"replace": &transform{
						ApplyOn: "name",
						Old:     "name",
						New:     "new_name",
					},
				},
				{
					"replace": &transform{
						ApplyOn: "name",
						Old:     "tag",
						New:     "new_tag",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"name": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"new_name": "foo",
						}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"tag": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"new_tag": "foo",
						}},
				},
			},
		},
	},
	"trim_prefix": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"^prefix_"},
			"transforms": []map[string]*transform{
				{
					"trim-prefix": &transform{
						ApplyOn: "name",
						Prefix:  "prefix_",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"prefix_name": "foo",
						},
						Values: map[string]interface{}{
							"prefix_name": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"prefix_name": "foo",
						},
						Values: map[string]interface{}{
							"name": "foo",
						}},
				},
			},
		},
	},
	"trim-suffix": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"_suffix$"},
			"transforms": []map[string]*transform{
				{
					"trim-suffix": &transform{
						ApplyOn: "name",
						Suffix:  "_suffix",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"name_suffix": "foo",
						},
						Values: map[string]interface{}{
							"name_suffix": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"name_suffix": "foo",
						},
						Values: map[string]interface{}{
							"name": "foo",
						}},
				},
			},
		},
	},
	"title": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"title"},
			"transforms": []map[string]*transform{
				{
					"title": &transform{
						ApplyOn: "name",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"title": "foo",
						},
						Values: map[string]interface{}{
							"title": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"title": "foo",
						},
						Values: map[string]interface{}{
							"Title": "foo",
						}},
				},
			},
		},
	},
	"to_upper": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"to_be_capitalized"},
			"transforms": []map[string]*transform{
				{
					"to-upper": &transform{
						ApplyOn: "name",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"to_be_capitalized": "foo",
						},
						Values: map[string]interface{}{
							"to_be_capitalized": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"to_be_capitalized": "foo",
						},
						Values: map[string]interface{}{
							"TO_BE_CAPITALIZED": "foo",
						}},
				},
			},
		},
	},
	"to_lower": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"TO_BE_LOWERED"},
			"transforms": []map[string]*transform{
				{
					"to-lower": &transform{
						ApplyOn: "name",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"TO_BE_LOWERED": "foo",
						},
						Values: map[string]interface{}{
							"TO_BE_LOWERED": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"TO_BE_LOWERED": "foo",
						},
						Values: map[string]interface{}{
							"to_be_lowered": "foo",
						}},
				},
			},
		},
	},
	"split": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"path/to/a/resource"},
			"transforms": []map[string]*transform{
				{
					"split": &transform{
						ApplyOn:     "name",
						SplitOn:     "/",
						JoinWith:    "_",
						IgnoreFirst: 2,
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"path/to/a/resource": "foo",
						},
						Values: map[string]interface{}{
							"path/to/a/resource": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"path/to/a/resource": "foo",
						},
						Values: map[string]interface{}{
							"a_resource": "foo",
						}},
				},
			},
		},
	},
	"path_base": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"path/to/a/resource"},
			"transforms": []map[string]*transform{
				{
					"path-base": &transform{
						ApplyOn: "name",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"path/to/a/resource": "foo",
						},
						Values: map[string]interface{}{
							"path/to/a/resource": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"path/to/a/resource": "foo",
						},
						Values: map[string]interface{}{
							"resource": "foo",
						}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"path/to/a/resource": "foo",
						},
						Values: map[string]interface{}{
							"path/to/a/resource": 0,
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"path/to/a/resource": "foo",
						},
						Values: map[string]interface{}{
							"resource": 0,
						}},
				},
			},
		},
	},
	"replace_regex": {
		processorType: processorType,
		processor: map[string]interface{}{
			"value-names": []string{"."},
			"tag-names":   []string{"."},
			"debug":       true,
			"transforms": []map[string]*transform{
				{
					"replace": &transform{
						ApplyOn: "name",
						Old:     "-state$",
						New:     "-state-code",
					},
				},
				{
					"replace": &transform{
						ApplyOn: "name",
						Old:     "-tag$",
						New:     "-better-tag",
					},
				},
			},
		},
		tests: []item{
			{
				input:  nil,
				output: nil,
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"interface-oper-state": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Values: map[string]interface{}{
							"interface-oper-state-code": "foo",
						}},
				},
			},
			{
				input: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"my-tag": "foo",
						}},
				},
				output: []*formatters.EventMsg{
					{
						Tags: map[string]string{
							"my-better-tag": "foo",
						}},
				},
			},
		},
	},
}

// cloneEvents copies the events, the processor changes its input in place.
func cloneEvents(evs []*formatters.EventMsg) []*formatters.EventMsg {
	result := make([]*formatters.EventMsg, 0, len(evs))
	for _, ev := range evs {
		if ev == nil {
			result = append(result, nil)
			continue
		}
		c := *ev
		c.Tags = maps.Clone(ev.Tags)
		c.Values = maps.Clone(ev.Values)
		result = append(result, &c)
	}
	return result
}

func TestEventStrings(t *testing.T) {
	for name, ts := range testset {
		if pi, ok := formatters.EventProcessors[ts.processorType]; ok {
			t.Log("found processor")
			p := pi()
			err := p.Init(ts.processor)
			if err != nil {
				t.Errorf("failed to initialize processors: %v", err)
				return
			}
			t.Logf("initialized for test %s: %+v", name, p)
			for i, item := range ts.tests {
				t.Run(name, func(t *testing.T) {
					t.Logf("running test item %d", i)
					outs := p.Apply(cloneEvents(item.input)...)
					for j := range outs {
						if !reflect.DeepEqual(outs[j], item.output[j]) {
							t.Logf("failed at event strings, item %d, index %d", i, j)
							t.Logf("expected: %#v", item.output[j])
							t.Logf("     got: %#v", outs[j])
							t.Fail()
						}
					}
				})
			}
		}
	}
}
