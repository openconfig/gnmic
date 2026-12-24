// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"reflect"
	"testing"

	"github.com/openconfig/goyang/pkg/yang"
)

var collapseTestSet = map[string][]string{
	"1": {
		"",
		"/",
	},
	"2": {
		"/prefix1:elem1[key1=*]/prefix1:elem2/prefix2:elem3/prefix2:elem4",
		"/prefix1:elem1[key1=*]/elem2/prefix2:elem3/elem4",
	},
	"3": {
		"/prefix1:elem1[key1=*]/prefix1:elem2/prefix2:elem3/prefix2:elem4",
		"/prefix1:elem1[key1=*]/elem2/prefix2:elem3/elem4",
	},
	"4": {
		"/fake_prefix:",
		"/fake_prefix:",
	},
	"5": {
		"/:fake_prefix",
		"/:fake_prefix",
	},
	"6": {
		"/elem1/prefix1:elem2/prefix1:elem3",
		"/elem1/prefix1:elem2/elem3",
	},
}

func TestCollapsePrefixes(t *testing.T) {
	for name, item := range collapseTestSet {
		t.Run(name, func(t *testing.T) {
			r := collapsePrefixes(item[0])
			if r != item[1] {
				t.Logf("failed at item %q", name)
				t.Logf("expected: %q", item[1])
				t.Logf("	 got: %q", r)
				t.Fail()
			}
		})
	}
}

const schemaInfoModule = `module demo {
  yang-version 1.1;
  namespace "urn:example:demo";
  prefix d;
  typedef admin-state {
    type enumeration { enum enable; enum disable; }
  }
  container action {
    leaf admin { type admin-state; }
    choice kind {
      mandatory true;
      case accept {
        leaf rate { type uint32; }
      }
      container drop {
        presence "drop matching packets";
        leaf log { type boolean; }
      }
    }
    choice outer {
      case a {
        choice inner {
          leaf b { type string; mandatory true; }
        }
      }
    }
  }
}`

// generateTestPaths returns the generated paths of a module named demo, by path.
func generateTestPaths(t *testing.T, module string) map[string]*generatedPath {
	t.Helper()
	ms := yang.NewModules()
	if err := ms.Parse(module, "demo.yang"); err != nil {
		t.Fatal(err)
	}
	if errs := ms.Process(); len(errs) > 0 {
		t.Fatal(errs)
	}
	root, errs := ms.GetModule("demo")
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	a := &App{}
	paths := make(map[string]*generatedPath)
	for _, e := range root.Dir {
		for _, n := range collectSchemaNodes(e, false) {
			if n.IsChoice() || n.IsCase() {
				continue
			}
			gp := a.generatePath(n, "xpath")
			paths[gp.Path] = gp
		}
	}
	return paths
}

func TestGeneratePathEnumTypedef(t *testing.T) {
	gp, ok := generateTestPaths(t, schemaInfoModule)["/action/admin"]
	if !ok {
		t.Fatal("path /action/admin not generated")
	}
	want := []string{"disable", "enable"}
	if !reflect.DeepEqual(gp.EnumValues, want) {
		t.Errorf("enum-values: got %v, want %v", gp.EnumValues, want)
	}
}

func TestGeneratePathSchemaInfo(t *testing.T) {
	got := generateTestPaths(t, schemaInfoModule)
	kindDrop := []*generatedChoice{{Choice: "kind", Case: "drop", Mandatory: true}}
	tests := []struct {
		path      string
		choices   []*generatedChoice
		mandatory bool
		presence  bool
	}{
		{path: "/action"},
		{path: "/action/admin"},
		{path: "/action/rate", choices: []*generatedChoice{{Choice: "kind", Case: "accept", Mandatory: true}}},
		{path: "/action/drop", choices: kindDrop, presence: true},
		{path: "/action/drop/log", choices: kindDrop},
		{path: "/action/b", choices: []*generatedChoice{{Choice: "outer", Case: "a"}, {Choice: "inner", Case: "b"}}, mandatory: true},
	}
	if len(got) != len(tests) {
		t.Fatalf("got %d paths, want %d: %v", len(got), len(tests), got)
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			gp, ok := got[tt.path]
			if !ok {
				t.Fatalf("path %q not generated", tt.path)
			}
			if !reflect.DeepEqual(gp.Choices, tt.choices) {
				t.Errorf("choices: got %+v, want %+v", gp.Choices, tt.choices)
			}
			if gp.Mandatory != tt.mandatory {
				t.Errorf("mandatory: got %v, want %v", gp.Mandatory, tt.mandatory)
			}
			if gp.Presence != tt.presence {
				t.Errorf("presence: got %v, want %v", gp.Presence, tt.presence)
			}
		})
	}
}

const statusModule = `module demo {
  yang-version 1.1;
  namespace "urn:example:demo";
  prefix d;
  grouping counters {
    leaf drops { type uint64; status deprecated; }
  }
  container system {
    leaf name { type string; }
    leaf mode {
      type enumeration {
        enum legacy { status obsolete; }
        enum standard;
      }
    }
    container bluetooth {
      status obsolete;
      leaf passkey { type string; }
      leaf pairing { type boolean; status deprecated; }
    }
    choice banner {
      status deprecated;
      leaf motd { type string; }
    }
    container stats {
      uses counters;
    }
    action reset {
      status deprecated;
      input { leaf delay { type uint32; } }
    }
    notification overheat {
      status obsolete;
      leaf temperature { type int32; }
    }
  }
  rpc reboot {
    status obsolete;
    input { leaf delay { type uint32; } }
  }
  rpc ping {
    input { leaf destination { type string; } }
  }
  notification link-down {
    status deprecated;
    leaf if-name { type string; }
  }
}`

func TestGeneratePathStatus(t *testing.T) {
	got := generateTestPaths(t, statusModule)
	want := map[string]string{
		"/system":                      "",
		"/system/name":                 "",
		"/system/mode":                 "",
		"/system/bluetooth":            "obsolete",
		"/system/bluetooth/passkey":    "obsolete",
		"/system/bluetooth/pairing":    "obsolete",
		"/system/motd":                 "deprecated",
		"/system/stats":                "",
		"/system/stats/drops":          "deprecated",
		"/system/reset":                "deprecated",
		"/system/overheat":             "obsolete",
		"/system/overheat/temperature": "obsolete",
		"/reboot":                      "obsolete",
		"/ping":                        "",
		"/link-down":                   "deprecated",
		"/link-down/if-name":           "deprecated",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d paths, want %d: %v", len(got), len(want), got)
	}
	for p, status := range want {
		t.Run(p, func(t *testing.T) {
			gp, ok := got[p]
			if !ok {
				t.Fatalf("path %q not generated", p)
			}
			if gp.Status != status {
				t.Errorf("status: got %q, want %q", gp.Status, status)
			}
		})
	}
}
