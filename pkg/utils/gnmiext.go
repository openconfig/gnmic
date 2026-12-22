package utils

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/openconfig/gnmi/proto/gnmi_ext"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/openconfig/gnmic/pkg/api/types"
)

type RegisteredExtensions map[int32]string

func ParseRegisteredExtensions(pairs []string) (RegisteredExtensions, error) {
	res := RegisteredExtensions{}

	for _, p := range pairs {
		idMsg := strings.Split(p, ":")

		if len(idMsg) < 2 {
			return nil, fmt.Errorf("'%s' registered extension has invalid format, 123:package.Message format is expected", p)
		}

		id, err := strconv.ParseInt(idMsg[0], 10, 32)

		if err != nil {
			return nil, err
		}

		res[int32(id)] = idMsg[1]
	}

	return res, nil
}

// ExtensionTags builds event tags from the registered gNMI extensions of a response, following
// the extension-tags rules of its subscription. The payload of a registered extension is read as
// raw protobuf wire format, so no message definition is needed.
//
// A rule adds no tag when the response has no extension with the rule's id, when the payload is
// malformed, or when the field has another wire type than configured. When the extension is
// present but the field is not, the rule's default is used, if it has one. It returns nil when
// there is nothing to add.
func ExtensionTags(exts []*gnmi_ext.Extension, rules []*types.ExtensionTag) map[string]string {
	if len(exts) == 0 || len(rules) == 0 {
		return nil
	}
	var tags map[string]string
	for _, rule := range rules {
		payload, ok := registeredExtensionPayload(exts, rule.ID)
		if !ok {
			continue
		}
		value, found, valid := readExtensionField(payload, rule)
		switch {
		case !valid:
			continue
		case !found && rule.Default != nil:
			value = *rule.Default
		case !found:
			continue
		}
		if tags == nil {
			tags = make(map[string]string, len(rules))
		}
		tags[rule.Tag] = value
	}
	return tags
}

// registeredExtensionPayload returns the payload of the first registered extension with the given id.
func registeredExtensionPayload(exts []*gnmi_ext.Extension, id int32) ([]byte, bool) {
	for _, ext := range exts {
		if reg := ext.GetRegisteredExt(); reg != nil && int32(reg.GetId()) == id {
			return reg.GetMsg(), true
		}
	}
	return nil, false
}

// readExtensionField scans a protobuf payload for the rule's field and returns its value as a
// string. When a field is repeated the last value wins, as in protobuf. valid is false when the
// payload is malformed or the field has another wire type than the rule expects.
func readExtensionField(b []byte, rule *types.ExtensionTag) (value string, found, valid bool) {
	for len(b) > 0 {
		num, wireType, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", false, false
		}
		b = b[n:]
		if int32(num) != rule.Field {
			if n = protowire.ConsumeFieldValue(num, wireType, b); n < 0 {
				return "", false, false
			}
			b = b[n:]
			continue
		}
		switch {
		case rule.IsString() && wireType == protowire.BytesType:
			v, n := protowire.ConsumeBytes(b)
			if n < 0 || !utf8.Valid(v) {
				return "", false, false
			}
			value, found, b = string(v), true, b[n:]
		case !rule.IsString() && wireType == protowire.VarintType:
			v, n := protowire.ConsumeVarint(b)
			if n < 0 {
				return "", false, false
			}
			value, found, b = strconv.FormatUint(v, 10), true, b[n:]
		default:
			return "", false, false
		}
	}
	return value, found, true
}
