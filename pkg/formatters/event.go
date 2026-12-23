// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package formatters

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"

	flattener "github.com/karimra/go-map-flattener"
	"github.com/openconfig/gnmi/proto/gnmi"
)

var stringBuilderPool = sync.Pool{
	New: func() any {
		return new(strings.Builder)
	},
}

// EventMsg represents a gNMI update message,
// The name is derived from the subscription in case the update was received in a subscribeResponse
// the tags are derived from the keys in gNMI path as well as some metadata from the subscription.
type EventMsg struct {
	Name      string                 `json:"name,omitempty"`
	Timestamp int64                  `json:"timestamp,omitempty"`
	Tags      map[string]string      `json:"tags,omitempty"`
	Values    map[string]interface{} `json:"values,omitempty"`
	Deletes   []string               `json:"deletes,omitempty"`
	// Extensions are the gNMI extensions of the response the event was built from.
	Extensions []any `json:"extensions,omitempty"`
}

func (e *EventMsg) String() string {
	b, _ := json.Marshal(e)
	return string(b)
}

// ResponseToEventMsgs returns valid events alongside any update decode errors.
// Atomic notifications are accepted or rejected as a unit before processing.
func ResponseToEventMsgs(name string, rsp *gnmi.SubscribeResponse, meta map[string]string, eps ...EventProcessor) ([]*EventMsg, error) {
	if rsp == nil {
		return nil, nil
	}
	evs := make([]*EventMsg, 0)
	switch rsp := rsp.Response.(type) {
	case *gnmi.SubscribeResponse_Update:
		var err error
		evs, err = notificationToEvents(name, rsp.Update, meta)
		if err == nil || len(evs) > 0 {
			for _, ep := range eps {
				evs = ep.Apply(evs...)
			}
		}
		return evs, err
	}
	return evs, nil
}

// GetResponseToEventMsgs preserves valid notifications alongside decode errors.
func GetResponseToEventMsgs(rsp *gnmi.GetResponse, meta map[string]string, eps ...EventProcessor) ([]*EventMsg, error) {
	if rsp == nil {
		return nil, nil
	}
	evs := make([]*EventMsg, 0, len(rsp.GetNotification()))
	var errs []error
	for _, notif := range rsp.GetNotification() {
		uevs, err := notificationToEvents("get-request", notif, meta)
		if err != nil {
			errs = append(errs, err)
		}
		evs = append(evs, uevs...)
	}
	err := errors.Join(errs...)
	if err == nil || len(evs) > 0 {
		for _, ep := range eps {
			evs = ep.Apply(evs...)
		}
	}
	return evs, err
}

func notificationToEvents(name string, notification *gnmi.Notification, meta map[string]string) ([]*EventMsg, error) {
	prefix, tags := tagsFromGNMIPath(notification.GetPrefix())
	events, err := updatesToEvent(name, prefix, notification.GetTimestamp(), notification.GetUpdate(), tags, meta)
	if err != nil {
		err = fmt.Errorf("decode %q notification from %q (target %q): %w", name, meta["source"], notification.GetPrefix().GetTarget(), err)
	}
	if err != nil && notification.GetAtomic() {
		return nil, err
	}
	for _, path := range notification.GetDelete() {
		event := deleteToEvent(name, prefix, notification.GetTimestamp(), path, tags)
		addMetaTags(event, meta)
		events = append(events, event)
	}
	return events, err
}

func updatesToEvent(name, prefix string, ts int64, upds []*gnmi.Update, tags, meta map[string]string) ([]*EventMsg, error) {
	evs := make([]*EventMsg, 0, len(upds))
	var errs []error
	for _, upd := range upds {
		e, err := updateToEvent(name, prefix, ts, upd, tags)
		if err != nil {
			path, _ := tagsFromGNMIPath(upd.GetPath())
			errs = append(errs, fmt.Errorf("decode update %s/%s for %q: %w", strings.TrimRight(prefix, "/"), strings.TrimLeft(path, "/"), name, err))
			continue
		}
		addMetaTags(e, meta)
		if (e != nil && e != &EventMsg{}) {
			evs = append(evs, e)
		}
	}
	return evs, errors.Join(errs...)
}

func updateToEvent(name, prefix string, ts int64, upd *gnmi.Update, tags map[string]string) (*EventMsg, error) {
	e := &EventMsg{
		Name:      name,
		Timestamp: ts,
		Tags:      make(map[string]string),
		Values:    make(map[string]interface{}),
	}
	for k, v := range tags {
		e.Tags[k] = v
	}
	pathName, pTags := tagsFromGNMIPath(upd.GetPath())
	psb := stringBuilderPool.Get().(*strings.Builder)
	defer func() {
		psb.Reset()
		stringBuilderPool.Put(psb)
	}()
	psb.WriteString(strings.TrimRight(prefix, "/"))
	psb.WriteString("/")
	psb.WriteString(strings.TrimLeft(pathName, "/"))
	pathName = psb.String()
	for k, v := range pTags {
		if vv, ok := e.Tags[k]; ok {
			if v != vv {
				e.Tags[fmt.Sprintf("%s_%s", pathName, k)] = v
			}
			continue
		}
		e.Tags[k] = v
	}
	var err error
	e.Values, err = getValueFlat(pathName, upd.GetVal())
	if err != nil {
		return nil, err
	}
	return e, nil
}

func deleteToEvent(name, prefix string, ts int64, del *gnmi.Path, tags map[string]string) *EventMsg {
	e := &EventMsg{
		Name:      name,
		Timestamp: ts,
		Tags:      make(map[string]string),
		Deletes:   make([]string, 0, 1),
	}
	for k, v := range tags {
		e.Tags[k] = v
	}
	pathName, pTags := tagsFromGNMIPath(del)
	psb := stringBuilderPool.Get().(*strings.Builder)
	defer func() {
		psb.Reset()
		stringBuilderPool.Put(psb)
	}()
	psb.WriteString(strings.TrimRight(prefix, "/"))
	psb.WriteString("/")
	psb.WriteString(strings.TrimLeft(pathName, "/"))
	pathName = psb.String()
	for k, v := range pTags {
		if vv, ok := e.Tags[k]; ok {
			if v != vv {
				e.Tags[fmt.Sprintf("%s_%s", pathName, k)] = v
			}
			continue
		}
		e.Tags[k] = v
	}
	e.Deletes = append(e.Deletes, pathName)
	return e
}

// tagsFromGNMIPath returns a string representation of the gNMI path without keys,
// as well as a map of the keys in the path.
// the key map will also contain a target value if present in the gNMI path.
func tagsFromGNMIPath(p *gnmi.Path) (string, map[string]string) {
	if p == nil {
		return "", nil
	}
	tags := make(map[string]string)
	sb := stringBuilderPool.Get().(*strings.Builder)
	defer func() {
		sb.Reset()
		stringBuilderPool.Put(sb)
	}()
	if p.Origin != "" {
		sb.WriteString(p.Origin)
		sb.WriteString(":")
	}
	for _, e := range p.GetElem() {
		if e.Name != "" {
			sb.WriteString("/")
			sb.WriteString(e.Name)
		}
		if e.Key != nil {
			ksb := stringBuilderPool.Get().(*strings.Builder)
			for k, v := range e.Key {
				if e.Name == "" {
					tags[k] = v
					continue
				}
				elems := strings.Split(e.Name, ":")
				ksb.WriteString(elems[len(elems)-1])
				ksb.WriteString("_")
				ksb.WriteString(k)
				tags[ksb.String()] = v
				ksb.Reset()
			}
			stringBuilderPool.Put(ksb)
		}
	}
	if p.GetTarget() != "" {
		tags["target"] = p.GetTarget()
	}
	return sb.String(), tags
}

func normalizeEmptyRFC7951(v any) any {
	switch t := v.(type) {
	case nil:
		// presence for 'empty'
		return true

	case []any:
		// handle single null element
		if len(t) == 1 && t[0] == nil {
			return true
		}
		// recurse to catch nested cases
		for i := range t {
			t[i] = normalizeEmptyRFC7951(t[i])
		}
		return t

	case map[string]any:
		// recurse to catch nested cases
		for k, vv := range t {
			t[k] = normalizeEmptyRFC7951(vv)
		}
		return t

	default:
		return v
	}
}

func getValueFlat(prefix string, updValue *gnmi.TypedValue) (map[string]interface{}, error) {
	if updValue == nil {
		return nil, nil
	}
	var jsondata []byte
	values := make(map[string]interface{})
	switch updValue.Value.(type) {
	case *gnmi.TypedValue_AsciiVal:
		values[prefix] = updValue.GetAsciiVal()
	case *gnmi.TypedValue_BoolVal:
		values[prefix] = updValue.GetBoolVal()
	case *gnmi.TypedValue_BytesVal:
		values[prefix] = updValue.GetBytesVal()
	case *gnmi.TypedValue_DecimalVal:
		//lint:ignore SA1019 still need DecimalVal for backward compatibility
		v := updValue.GetDecimalVal()
		values[prefix] = float64(v.Digits) / math.Pow10(int(v.Precision))
	case *gnmi.TypedValue_FloatVal:
		//lint:ignore SA1019 still need GetFloatVal for backward compatibility
		values[prefix] = updValue.GetFloatVal()
	case *gnmi.TypedValue_DoubleVal:
		values[prefix] = updValue.GetDoubleVal()
	case *gnmi.TypedValue_IntVal:
		values[prefix] = updValue.GetIntVal()
	case *gnmi.TypedValue_StringVal:
		values[prefix] = updValue.GetStringVal()
	case *gnmi.TypedValue_UintVal:
		values[prefix] = updValue.GetUintVal()
	case *gnmi.TypedValue_LeaflistVal:
		leafListVals := make([]interface{}, 0)
		for _, tv := range updValue.GetLeaflistVal().GetElement() {
			v, err := getValue(tv)
			if err != nil {
				return nil, err
			}
			leafListVals = append(leafListVals, v)
		}
		values[prefix] = leafListVals
	case *gnmi.TypedValue_ProtoBytes:
		values[prefix] = updValue.GetProtoBytes()
	case *gnmi.TypedValue_AnyVal:
		values[prefix] = updValue.GetAnyVal()
	case *gnmi.TypedValue_JsonIetfVal:
		jsondata = updValue.GetJsonIetfVal()
	case *gnmi.TypedValue_JsonVal:
		jsondata = updValue.GetJsonVal()
	}
	if len(jsondata) != 0 {
		var value interface{}
		err := json.Unmarshal(jsondata, &value)
		if err != nil {
			return nil, err
		}

		value = normalizeEmptyRFC7951(value)

		switch value := value.(type) {
		case map[string]interface{}:
			f := flattener.NewFlattener()
			f.SetPrefix(prefix)
			values, err = f.Flatten(value)
		default:
			values[prefix] = value
		}
		if err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (e *EventMsg) ToMap() map[string]interface{} {
	if e == nil {
		return nil
	}
	m := make(map[string]interface{})
	if e.Name != "" {
		m["name"] = e.Name
	}
	if e.Timestamp != 0 {
		m["timestamp"] = e.Timestamp
	}
	if len(e.Tags) > 0 {
		in := make(map[string]interface{})
		for k, v := range e.Tags {
			in[k] = v
		}
		m["tags"] = in
	}
	if len(e.Values) > 0 {
		m["values"] = e.Values
	}
	if len(e.Deletes) > 0 {
		deletes := make([]interface{}, len(e.Deletes))
		for index, path := range e.Deletes {
			deletes[index] = path
		}
		m["deletes"] = deletes
	}
	if len(e.Extensions) > 0 {
		m[extensionsField] = e.Extensions
	}
	return m
}

func EventFromMap(m map[string]interface{}) (*EventMsg, error) {
	if m == nil {
		return nil, nil
	}
	e := new(EventMsg)

	if v, ok := m["name"]; ok {
		switch v := v.(type) {
		case string:
			e.Name = v
		default:
			return nil, fmt.Errorf("could not convert map to event message, name it not a string")
		}
	}
	if v, ok := m["timestamp"]; ok {
		i := num64(v)
		if i == nil {
			return nil, fmt.Errorf("could not convert map to event message, timestamp is not an int64: %T", v)
		}
		switch i := i.(type) {
		case int64:
			e.Timestamp = i
		case uint64:
			e.Timestamp = int64(i)
		}

	}
	if v, ok := m["tags"]; ok {
		switch v := v.(type) {
		case map[string]string:
			e.Tags = v
		case map[string]interface{}:
			e.Tags = make(map[string]string)
			for k, v := range v {
				e.Tags[k], _ = v.(string)
			}
		default:
			return nil, fmt.Errorf("could not convert map to event message, tags are not a map[string]string")
		}
	}
	if v, ok := m["values"]; ok {
		switch v := v.(type) {
		case map[string]interface{}:
			e.Values = v
		case map[string]string:
			e.Values = make(map[string]interface{})
			for k, v := range v {
				e.Values[k] = v
			}
		default:
			return nil, fmt.Errorf("could not convert map to event message, values are not a map[string]interface{}")
		}
	}
	if v, ok := m["deletes"]; ok {
		switch v := v.(type) {
		case []string:
			e.Deletes = v
		case []interface{}:
			for _, d := range v {
				if ds, ok := d.(string); ok {
					e.Deletes = append(e.Deletes, ds)
				}
			}
		default:
			return nil, fmt.Errorf("could not convert map to event message, name it not a string")
		}
	}
	if v, ok := m[extensionsField]; ok {
		exts, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("could not convert map to event message, extensions are not a list: %T", v)
		}
		e.Extensions = exts
	}
	return e, nil
}

func num64(n interface{}) interface{} {
	switch n := n.(type) {
	case int:
		return int64(n)
	case int8:
		return int64(n)
	case int16:
		return int64(n)
	case int32:
		return int64(n)
	case int64:
		return int64(n)
	case uint:
		return uint64(n)
	case uintptr:
		return uint64(n)
	case uint8:
		return uint64(n)
	case uint16:
		return uint64(n)
	case uint32:
		return uint64(n)
	case uint64:
		return uint64(n)
	case float64:
		return uint64(n)
	}
	return nil
}

func addMetaTags(e *EventMsg, meta map[string]string) {
	for k, v := range meta {
		if k == "format" {
			continue
		}
		if _, ok := e.Tags[k]; ok {
			e.Tags[fmt.Sprintf("meta_%s", k)] = v
			continue
		}
		e.Tags[k] = v
	}
}
