package formatters

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/fullstorydev/grpcurl"
	//lint:ignore SA1019 grpcurl still returns desc descriptors
	"github.com/jhump/protoreflect/desc"
	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmi/proto/gnmi_ext"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/openconfig/gnmic/pkg/utils"
)

const extensionsField = "extensions"

// ExtensionDecoder decodes the payload of registered gNMI extensions using their
// protobuf definitions. A nil ExtensionDecoder is valid and leaves the payloads
// encoded.
type ExtensionDecoder struct {
	messages map[int32]protoreflect.MessageDescriptor
}

// NewExtensionDecoder loads the messages of the registered extensions, given as
// "id:package.Message", from the proto files. It returns nil if there are no
// registered extensions or no proto files.
func NewExtensionDecoder(protoDirs, protoFiles, registeredExtensions []string) (*ExtensionDecoder, error) {
	if len(protoFiles) == 0 || len(registeredExtensions) == 0 {
		return nil, nil
	}
	registered, err := utils.ParseRegisteredExtensions(registeredExtensions)
	if err != nil {
		return nil, err
	}
	source, err := grpcurl.DescriptorSourceFromProtoFiles(protoDirs, protoFiles...)
	if err != nil {
		return nil, fmt.Errorf("load extensions proto files: %w", err)
	}
	d := &ExtensionDecoder{messages: make(map[int32]protoreflect.MessageDescriptor, len(registered))}
	for id, name := range registered {
		symbol, err := source.FindSymbol(name)
		if err != nil {
			return nil, fmt.Errorf("registered extension %d: %w", id, err)
		}
		md, ok := symbol.(*desc.MessageDescriptor)
		if !ok {
			return nil, fmt.Errorf("registered extension %d: %q is not a message", id, name)
		}
		d.messages[id] = md.UnwrapMessage()
	}
	return d, nil
}

// decode converts gNMI extensions to generic JSON values, using the field names
// of their proto definition. The result only contains types that event
// processors and event plugins can handle.
// A registered extension that fails to decode keeps its encoded payload, it is
// returned alongside the error.
func (d *ExtensionDecoder) decode(exts []*gnmi_ext.Extension) ([]any, error) {
	if len(exts) == 0 {
		return nil, nil
	}
	result := make([]any, 0, len(exts))
	var errs []error
	for _, ext := range exts {
		m, err := protoToMap(ext)
		if err != nil {
			errs = append(errs, fmt.Errorf("extension: %w", err))
			continue
		}
		if reg := ext.GetRegisteredExt(); reg != nil && d != nil {
			if md, ok := d.messages[int32(reg.GetId())]; ok {
				msg, err := decodePayload(md, reg.GetMsg())
				if err != nil {
					errs = append(errs, fmt.Errorf("registered extension %d: %w", reg.GetId(), err))
				} else if regMap, ok := m["registered_ext"].(map[string]any); ok {
					regMap["msg"] = msg
				}
			}
		}
		result = append(result, m)
	}
	return result, errors.Join(errs...)
}

func decodePayload(md protoreflect.MessageDescriptor, b []byte) (map[string]any, error) {
	msg := dynamicpb.NewMessage(md)
	if err := proto.Unmarshal(b, msg); err != nil {
		return nil, err
	}
	return protoToMap(msg)
}

func protoToMap(msg proto.Message) (map[string]any, error) {
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		return nil, err
	}
	m := make(map[string]any)
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// SubscribeResponseToEventMsgs is like the function ResponseToEventMsgs, but the
// events include the extensions of the response. A response that has extensions
// without any update or delete also results in an event.
// It is meant for writing events as is. Outputs that convert events to metrics
// should use ResponseToEventMsgs.
func (o *MarshalOptions) SubscribeResponseToEventMsgs(name string, rsp *gnmi.SubscribeResponse, meta map[string]string, eps ...EventProcessor) ([]*EventMsg, error) {
	if len(rsp.GetExtension()) == 0 {
		return ResponseToEventMsgs(name, rsp, meta, eps...)
	}
	// processors are applied once the extensions are set
	evs, err := ResponseToEventMsgs(name, rsp, meta)
	exts, extErr := o.ExtensionDecoder.decode(rsp.GetExtension())
	notif := rsp.GetUpdate()
	if len(exts) > 0 && len(notif.GetUpdate()) == 0 && len(notif.GetDelete()) == 0 {
		evs = append(evs, extensionsEvent(name, notif, meta))
	}
	for _, ev := range evs {
		ev.Extensions = exts
	}
	if len(evs) > 0 {
		for _, ep := range eps {
			evs = ep.Apply(evs...)
		}
	}
	return evs, errors.Join(err, extErr)
}

// extensionsEvent creates the event of a response without updates or deletes.
func extensionsEvent(name string, notif *gnmi.Notification, meta map[string]string) *EventMsg {
	ev := &EventMsg{
		Name:      name,
		Timestamp: notif.GetTimestamp(),
		Tags:      make(map[string]string),
	}
	if ev.Timestamp == 0 {
		// only notifications carry a timestamp
		ev.Timestamp = time.Now().UnixNano()
	}
	_, tags := tagsFromGNMIPath(notif.GetPrefix())
	for k, v := range tags {
		ev.Tags[k] = v
	}
	addMetaTags(ev, meta)
	return ev
}

// MergeExtensions returns the extensions in a followed by those in b that are
// not already present. Events built from the same response carry the same
// extensions, merging them must not repeat the extensions.
func MergeExtensions(a, b []any) []any {
	if len(b) == 0 {
		return a
	}
	result := make([]any, len(a), len(a)+len(b))
	copy(result, a)
OUTER:
	for _, eb := range b {
		for _, ea := range result {
			if reflect.DeepEqual(ea, eb) {
				continue OUTER
			}
		}
		result = append(result, eb)
	}
	return result
}

// flat returns the extensions as a map of flat paths to values. Payloads that
// fail to decode are kept encoded, they must not prevent printing the updates.
func (d *ExtensionDecoder) flat(exts []*gnmi_ext.Extension) map[string]any {
	decoded, _ := d.decode(exts)
	result := make(map[string]any)
	for i, ext := range decoded {
		flattenExtension(fmt.Sprintf("%s[%d]", extensionsField, i), ext, result)
	}
	return result
}

func flattenExtension(prefix string, v any, result map[string]any) {
	m, ok := v.(map[string]any)
	if !ok {
		result[prefix] = v
		return
	}
	if len(m) == 0 {
		result[prefix] = "{}"
		return
	}
	for k, vv := range m {
		flattenExtension(prefix+"/"+k, vv, result)
	}
}
