// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/manifoldco/promptui"
	"github.com/openconfig/goyang/pkg/yang"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/openconfig/gnmic/pkg/api/path"
)

type pathGenOpts struct {
	search        bool
	withDescr     bool
	withTypes     bool
	withPrefix    bool
	pathType      string
	stateOnly     bool
	configOnly    bool
	json          bool
	withNonLeaves bool
}

type generatedPath struct {
	Path           string   `json:"path,omitempty"`
	PathWithPrefix string   `json:"path-with-prefix,omitempty"`
	Type           string   `json:"type,omitempty"`
	EnumValues     []string `json:"enum-values,omitempty"`
	Description    string   `json:"description,omitempty"`
	Default        string   `json:"default,omitempty"`
	IsState        bool     `json:"is-state,omitempty"`
	Namespace      string   `json:"namespace,omitempty"`
	FeatureList    []string `json:"if-features,omitempty"`
	// Choices lists the choice and case of each choice node above the
	// node, from the root down. They are not in the path, but a node in one
	// case excludes the nodes of the other cases.
	Choices   []*generatedChoice `json:"choices,omitempty"`
	Mandatory bool               `json:"mandatory,omitempty"`
	Presence  bool               `json:"presence,omitempty"`
	// Status is deprecated or obsolete when the node or a node above it,
	// choices and cases included, has that status; it is empty when current.
	Status string `json:"status,omitempty"`
}

// yangStatusRank orders the YANG statuses, so a node takes the strongest
// status of the nodes above it.
var yangStatusRank = map[string]int{"current": 0, "deprecated": 1, "obsolete": 2}

func yangStatus(n yang.Node) string {
	var status *yang.Value
	switch n := n.(type) {
	case *yang.Container:
		status = n.Status
	case *yang.Leaf:
		status = n.Status
	case *yang.LeafList:
		status = n.Status
	case *yang.List:
		status = n.Status
	case *yang.Choice:
		status = n.Status
	case *yang.Case:
		status = n.Status
	case *yang.AnyXML:
		status = n.Status
	case *yang.AnyData:
		status = n.Status
	case *yang.RPC:
		status = n.Status
	case *yang.Notification:
		status = n.Status
	case *yang.Action:
		status = n.Status
	}
	if status == nil {
		return "current"
	}
	return status.Name
}

type generatedChoice struct {
	Choice    string `json:"choice"`
	Case      string `json:"case"`
	Mandatory bool   `json:"mandatory,omitempty"`
}

func (a *App) PathCmdRun(d, f, e []string, pgo pathGenOpts) error {
	err := a.generateYangSchema(f, e)
	if err != nil {
		return err
	}
	gpaths := make([]*generatedPath, 0, 256)
	collected := make([]*yang.Entry, 0, 256)
	for _, entry := range a.SchemaTree.Dir {
		collected = append(collected, collectSchemaNodes(entry, !pgo.withNonLeaves)...)
	}
	for _, entry := range collected {
		// don't produce such paths in case of non-leaves
		if entry.IsCase() || entry.IsChoice() {
			continue
		}
		if !pgo.stateOnly && !pgo.configOnly || pgo.stateOnly && pgo.configOnly {
			gpaths = append(gpaths, a.generatePath(entry, pgo.pathType))
			continue
		}
		state := isState(entry)
		if state && pgo.stateOnly {
			gpaths = append(gpaths, a.generatePath(entry, pgo.pathType))
			continue
		}
		if !state && pgo.configOnly {
			gpaths = append(gpaths, a.generatePath(entry, pgo.pathType))
			continue
		}
	}
	sort.Slice(gpaths, func(i, j int) bool {
		return gpaths[i].Path < gpaths[j].Path
	})
	for _, gp := range gpaths {
		gp.PathWithPrefix = collapsePrefixes(gp.PathWithPrefix)
	}
	if pgo.json {
		b, err := json.MarshalIndent(gpaths, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, string(b))
		return nil
	}

	if len(gpaths) == 0 {
		return errors.New("no results found")
	}

	// regular print
	if !pgo.search {
		sb := new(strings.Builder)
		for _, gp := range gpaths {
			sb.Reset()
			if pgo.withPrefix {
				sb.WriteString(gp.PathWithPrefix)
			} else {
				sb.WriteString(gp.Path)
			}
			if pgo.withTypes {
				sb.WriteString("\t(type=")
				sb.WriteString(gp.Type)
				sb.WriteString(")")
			}
			if pgo.withDescr {
				sb.WriteString("\n")
				sb.WriteString(indent("\t", gp.Description))
			}
			fmt.Fprintln(os.Stdout, sb.String())
		}
		return nil
	}
	// search
	paths := make([]string, 0, len(gpaths))
	for _, gp := range gpaths {
		paths = append(paths, gp.Path)
	}
	p := promptui.Select{
		Label:        "select path",
		Items:        paths,
		Size:         10,
		Stdout:       os.Stdout,
		HideSelected: true,
		Searcher: func(input string, index int) bool {
			kws := strings.Split(input, " ")
			result := true
			for _, kw := range kws {
				if strings.HasPrefix(kw, "!") {
					kw = strings.TrimLeft(kw, "!")
					if kw == "" {
						continue
					}
					result = result && !strings.Contains(paths[index], kw)
				} else {
					result = result && strings.Contains(paths[index], kw)
				}
			}
			return result
		},
		Keys: &promptui.SelectKeys{
			Prev:     promptui.Key{Code: promptui.KeyPrev, Display: promptui.KeyPrevDisplay},
			Next:     promptui.Key{Code: promptui.KeyNext, Display: promptui.KeyNextDisplay},
			PageUp:   promptui.Key{Code: promptui.KeyBackward, Display: promptui.KeyBackwardDisplay},
			PageDown: promptui.Key{Code: promptui.KeyForward, Display: promptui.KeyForwardDisplay},
			Search:   promptui.Key{Code: ':', Display: ":"},
		},
	}
	index, selected, err := p.Run()
	if err != nil {
		return err
	}
	fmt.Println(selected)
	fmt.Println(a.generateTypeInfo(collected[index]))

	return nil
}

func (a *App) PathPreRunE(cmd *cobra.Command, args []string) error {
	a.Config.SetLocalFlagsFromFile(cmd)
	if a.Config.PathSearch && a.Config.PathWithDescr {
		return errors.New("flags --search and --descr cannot be used together")
	}
	if a.Config.LocalFlags.PathPathType != "xpath" && a.Config.LocalFlags.PathPathType != "gnmi" {
		return errors.New("path-type must be one of 'xpath' or 'gnmi'")
	}
	return a.yangFilesPreProcessing()
}

func (a *App) PathRunE(cmd *cobra.Command, args []string) error {
	return a.PathCmdRun(
		a.Config.GlobalFlags.Dir,
		a.Config.GlobalFlags.File,
		a.Config.GlobalFlags.Exclude,
		pathGenOpts{
			search:     a.Config.LocalFlags.PathSearch,
			withDescr:  a.Config.LocalFlags.PathWithDescr,
			withTypes:  a.Config.LocalFlags.PathWithTypes,
			withPrefix: a.Config.LocalFlags.PathWithPrefix,
			pathType:   a.Config.LocalFlags.PathPathType,
			stateOnly:  a.Config.LocalFlags.PathState,
			configOnly: a.Config.LocalFlags.PathConfig,
		},
	)
}

func (a *App) InitPathFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&a.Config.LocalFlags.PathPathType, "path-type", "", "xpath", "path type xpath or gnmi")
	cmd.Flags().BoolVarP(&a.Config.LocalFlags.PathWithDescr, "descr", "", false, "print leaf description")
	cmd.Flags().BoolVarP(&a.Config.LocalFlags.PathWithPrefix, "with-prefix", "", false, "include module/submodule prefix in path elements")
	cmd.Flags().BoolVarP(&a.Config.LocalFlags.PathWithTypes, "types", "", false, "print leaf type")
	cmd.Flags().BoolVarP(&a.Config.LocalFlags.PathSearch, "search", "", false, "search through path list")
	cmd.Flags().BoolVarP(&a.Config.LocalFlags.PathState, "state-only", "", false, "generate paths only for YANG leafs representing state data")
	cmd.Flags().BoolVarP(&a.Config.LocalFlags.PathConfig, "config-only", "", false, "generate paths only for YANG leafs representing config data")
	cmd.LocalFlags().VisitAll(func(flag *pflag.Flag) {
		a.Config.FileConfig.BindPFlag(fmt.Sprintf("%s-%s", cmd.Name(), flag.Name), flag)
	})
}

func collectSchemaNodes(e *yang.Entry, leafOnly bool) []*yang.Entry {
	if e == nil {
		return []*yang.Entry{}
	}
	collected := make([]*yang.Entry, 0, 128)
	for _, child := range e.Dir {
		collected = append(collected,
			collectSchemaNodes(child, leafOnly)...)
	}

	if e.Parent != nil {
		switch {
		case e.Dir == nil && e.ListAttr != nil: // leaf-list
			fallthrough
		case e.Dir == nil: // leaf
			f := &yang.Entry{
				Parent:      e.Parent,
				Node:        e.Node,
				Name:        e.Name,
				Description: e.Description,
				Default:     e.Default,
				Units:       e.Units,
				Kind:        e.Kind,
				Config:      e.Config,
				Prefix:      e.Prefix,
				Mandatory:   e.Mandatory,
				Dir:         e.Dir,
				Key:         e.Key,
				Type:        e.Type,
				Exts:        e.Exts,
				ListAttr:    e.ListAttr,
				Extra:       make(map[string][]any),
			}
			for k, v := range e.Extra {
				f.Extra[k] = v
			}
			collected = append(collected, f)
		case e.ListAttr != nil: // list
			fallthrough
		default: // container
			if !leafOnly {
				collected = append(collected, e)
			}
			if len(e.Extra["if-feature"]) > 0 {
				for _, myleaf := range collected {
					if myleaf.Extra["if-feature"] == nil {
						myleaf.Extra["if-feature"] = e.Extra["if-feature"]
						continue
					}
				LOOP:
					for _, f := range e.Extra["if-feature"] {
						for _, mlf := range myleaf.Extra["if-feature"] {
							if ff, ok := f.(*yang.Value); ok && ff != nil {
								if mlff, ok := mlf.(*yang.Value); ok && mlff != nil {
									if ff.Source == nil || mlff.Source == nil {
										continue LOOP
									}
									if ff.Source.Argument == mlff.Source.Argument {
										continue LOOP
									}
									myleaf.Extra["if-feature"] = append(myleaf.Extra["if-feature"], f)
								}
							}
						}
					}
				}
			}
		}
	}
	return collected
}

func (a *App) generatePath(entry *yang.Entry, pType string) *generatedPath {
	gp := new(generatedPath)
	caseName := ""
	status := "current"
	for e := entry; e != nil && e.Parent != nil; e = e.Parent {
		if s := yangStatus(e.Node); yangStatusRank[s] > yangStatusRank[status] {
			status = s
		}
		if e.IsCase() {
			caseName = e.Name
			continue
		}
		if e.IsChoice() {
			gp.Choices = append([]*generatedChoice{{
				Choice:    e.Name,
				Case:      caseName,
				Mandatory: e.Mandatory == yang.TSTrue,
			}}, gp.Choices...)
			continue
		}
		elementName := e.Name
		prefixedElementName := e.Name
		if e.Prefix != nil {
			if e.Prefix.Parent != nil {
				prefixedElementName = fmt.Sprintf("%s:%s", e.Prefix.Parent.NName(), prefixedElementName)
			} else {
				prefixedElementName = fmt.Sprintf("%s:%s", e.Prefix.NName(), prefixedElementName)
			}
		}
		if e.Key != "" {
			for _, k := range strings.Fields(e.Key) {
				elementName = fmt.Sprintf("%s[%s=*]", elementName, k)
				prefixedElementName = fmt.Sprintf("%s[%s=*]", prefixedElementName, k)
			}
		}
		gp.Path = fmt.Sprintf("/%s%s", elementName, gp.Path)
		if e.Prefix != nil {
			gp.PathWithPrefix = fmt.Sprintf("/%s%s", prefixedElementName, gp.PathWithPrefix)
		}
	}
	if status != "current" {
		gp.Status = status
	}
	if ifFeature, ok := entry.Extra["if-feature"]; ok && ifFeature != nil {
	APPEND:
		for _, feature := range ifFeature {
			f, ok := feature.(*yang.Value)
			if !ok {
				continue
			}
			for _, ef := range gp.FeatureList {
				if ef == f.Source.Argument {
					continue APPEND
				}
			}
			gp.FeatureList = append(gp.FeatureList, strings.Split(f.Source.Argument, " and ")...)
		}
	}

	gp.Description = entry.Description
	if entry.Type != nil {
		gp.Type = entry.Type.Name
		// a typedef of an enumeration has its own name but the same values
		if entry.Type.Kind == yang.Yenum && entry.Type.Enum != nil {
			gp.EnumValues = entry.Type.Enum.Names()
		}
	} else if entry.IsList() {
		gp.Type = "[list]"
	} else {
		gp.Type = "[container]"
	}

	if entry.IsLeafList() {
		gp.Default = strings.Join(entry.DefaultValues(), ", ")
	} else {
		gp.Default, _ = entry.SingleDefaultValue()
	}

	gp.IsState = isState(entry)
	gp.Mandatory = entry.Mandatory == yang.TSTrue
	if c, ok := entry.Node.(*yang.Container); ok && c.Presence != nil {
		gp.Presence = true
	}
	gp.Namespace = entry.Namespace().NName()
	if pType == "gnmi" {
		gnmiPath, err := path.ParsePath(gp.Path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "path: %s could not be changed to gnmi format: %v\n", gp.Path, err)
		}
		gp.Path = gnmiPath.String()
	}
	return gp
}

func (a *App) generateTypeInfo(e *yang.Entry) string {
	if e == nil || e.Type == nil {
		return "unknown type"
	}
	t := e.Type
	rstr := fmt.Sprintf("- type: %s", t.Kind)
	switch t.Kind {
	case yang.Ybits:
		data := getAnnotation(e, "bits")
		if data != nil {
			rstr += fmt.Sprintf(" %v", data)
		}
	case yang.Yenum:
		data := getAnnotation(e, "enum")
		if data != nil {
			rstr += fmt.Sprintf(" %v", data)
		}
	case yang.Yleafref:
		rstr += fmt.Sprintf(" %q", t.Path)
	case yang.Yidentityref:
		rstr += fmt.Sprintf(" %q", t.IdentityBase.Name)
		if a.Config.LocalFlags.PathWithPrefix {
			data := getAnnotation(e, "prefix-qualified-identities")
			if data != nil {
				rstr += fmt.Sprintf(" %v", data)
			}
		} else {
			identities := make([]string, 0, 64)
			for i := range t.IdentityBase.Values {
				identities = append(identities, t.IdentityBase.Values[i].Name)
			}
			rstr += fmt.Sprintf(" %v", identities)
		}

	case yang.Yunion:
		unionlist := make([]string, 0, len(t.Type))
		for i := range t.Type {
			unionlist = append(unionlist, t.Type[i].Name)
		}
		rstr += fmt.Sprintf(" %v", unionlist)
	default:
	}
	rstr += "\n"

	if t.Root != nil {
		data := getAnnotation(e, "root.type")
		if data != nil && t.Kind.String() != data.(string) {
			rstr += fmt.Sprintf("- root.type: %v\n", data)
		}
	}
	if t.Units != "" {
		rstr += fmt.Sprintf("- units: %s\n", t.Units)
	}
	if t.Default != "" {
		rstr += fmt.Sprintf("- default: %q\n", t.Default)
	}
	if t.FractionDigits != 0 {
		rstr += fmt.Sprintf("- fraction-digits: %d\n", t.FractionDigits)
	}
	if len(t.Length) > 0 {
		rstr += fmt.Sprintf("- length: %s\n", t.Length)
	}
	if t.Kind == yang.YinstanceIdentifier && !t.OptionalInstance {
		rstr += "- required\n"
	}

	if len(t.Pattern) > 0 {
		rstr += fmt.Sprintf("- pattern: %s\n", strings.Join(t.Pattern, "|"))
	}
	b := yang.BaseTypedefs[t.Kind.String()].YangType
	if len(t.Range) > 0 && !t.Range.Equal(b.Range) {
		rstr += fmt.Sprintf("- range: %s\n", t.Range)
	}
	return rstr
}

func getAnnotation(entry *yang.Entry, name string) any {
	if entry.Annotation != nil {
		data, ok := entry.Annotation[name]
		if ok {
			return data
		}
	}
	return nil
}

func isState(e *yang.Entry) bool {
	if e.Config == yang.TSFalse {
		return true
	}
	if e.Parent != nil {
		return isState(e.Parent)
	}
	return false
}

// collapsePrefixes removes prefixes from path element names and keys
func collapsePrefixes(p string) string {
	gp, err := path.ParsePath(p)
	if err != nil {
		return p
	}
	parentPrefix := ""
	for _, pe := range gp.Elem {
		currentPrefix, name := getPrefixElem(pe.Name)
		if parentPrefix == "" || parentPrefix != currentPrefix {
			// first elem or updating parent prefix
			parentPrefix = currentPrefix
		} else if currentPrefix == parentPrefix {
			pe.Name = name
		}
	}
	return fmt.Sprintf("/%s", path.GnmiPathToXPath(gp, false))
}

// takes a path element name or a key name
// and returns the prefix and name
func getPrefixElem(pe string) (string, string) {
	if pe == "" {
		return "", ""
	}
	pes := strings.SplitN(pe, ":", 2)
	if len(pes) > 1 {
		return pes[0], pes[1]
	}
	return "", pes[0]
}
