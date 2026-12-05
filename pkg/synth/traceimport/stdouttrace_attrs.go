package traceimport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// Attribute value types as named by the typed stdouttrace encoding.
// sdkTypeComposite marks untyped arrays and objects, which carry no
// scalar value.
const (
	sdkTypeString    = "STRING"
	sdkTypeBool      = "BOOL"
	sdkTypeInt64     = "INT64"
	sdkTypeFloat64   = "FLOAT64"
	sdkTypeComposite = "COMPOSITE"
	sdkTypeEmpty     = "EMPTY"
)

const (
	sdkAttrKeyField   = "Key"
	sdkAttrValueField = "Value"
	typedSDKAttrSize  = 2
)

var jsonNull = []byte("null")

// sdkAttrs decodes a stdouttrace attribute list in either encoding the Go
// SDK exporter has written. Before v1.48.0 each attribute is
// {"Key":k,"Value":{"Type":t,"Value":v}}. From v1.48.0 the exporter uses the
// OpenTelemetry representation for non-OTLP protocols: span attributes are a
// list of single-entry objects {k:v} and the resource is one object {k:v}.
// That representation carries no type, so types are inferred from the JSON
// value: integral numbers become INT64, which means a float64 attribute with
// an integral value, written as 1 rather than 1.0, is read back as INT64.
type sdkAttrs []sdkAttr

func (a *sdkAttrs) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, jsonNull) {
		*a = nil
		return nil
	}
	if len(data) > 0 && data[0] == '{' {
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(data, &entries); err != nil {
			return fmt.Errorf("decoding attribute object: %w", err)
		}
		attrs, err := appendUntypedSDKAttrs(make(sdkAttrs, 0, len(entries)), entries)
		if err != nil {
			return err
		}
		*a = attrs
		return nil
	}

	var typed []sdkAttr
	if err := decodeNumbers(data, &typed); err == nil && allTyped(typed) {
		*a = typed
		return nil
	}

	var elems []map[string]json.RawMessage
	if err := json.Unmarshal(data, &elems); err != nil {
		return fmt.Errorf("decoding attribute list: %w", err)
	}
	attrs := make(sdkAttrs, 0, len(elems))
	for _, elem := range elems {
		attr, ok, err := typedSDKAttr(elem)
		if err != nil {
			return err
		}
		if ok {
			attrs = append(attrs, attr)
			continue
		}
		attrs, err = appendUntypedSDKAttrs(attrs, elem)
		if err != nil {
			return err
		}
	}
	*a = attrs
	return nil
}

func allTyped(attrs []sdkAttr) bool {
	for _, attr := range attrs {
		if attr.Key == "" || attr.Value.Type == "" {
			return false
		}
	}
	return true
}

func typedSDKAttr(elem map[string]json.RawMessage) (sdkAttr, bool, error) {
	if len(elem) != typedSDKAttrSize {
		return sdkAttr{}, false, nil
	}
	rawKey, hasKey := elem[sdkAttrKeyField]
	rawValue, hasValue := elem[sdkAttrValueField]
	if !hasKey || !hasValue {
		return sdkAttr{}, false, nil
	}
	var attr sdkAttr
	if err := json.Unmarshal(rawKey, &attr.Key); err != nil {
		return sdkAttr{}, false, fmt.Errorf("decoding attribute key: %w", err)
	}
	if err := decodeNumbers(rawValue, &attr.Value); err != nil {
		return sdkAttr{}, false, fmt.Errorf("decoding attribute %q: %w", attr.Key, err)
	}
	return attr, true, nil
}

func appendUntypedSDKAttrs(attrs sdkAttrs, entries map[string]json.RawMessage) (sdkAttrs, error) {
	for _, key := range sortedStringKeys(entries) {
		var value any
		if err := decodeNumbers(entries[key], &value); err != nil {
			return nil, fmt.Errorf("decoding attribute %q: %w", key, err)
		}
		attr := sdkAttr{Key: key}
		attr.Value.Type = untypedSDKType(value)
		attr.Value.Value = value
		attrs = append(attrs, attr)
	}
	return attrs, nil
}

func untypedSDKType(value any) string {
	switch v := value.(type) {
	case string:
		return sdkTypeString
	case bool:
		return sdkTypeBool
	case json.Number:
		if _, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			return sdkTypeInt64
		}
		return sdkTypeFloat64
	case nil:
		return sdkTypeEmpty
	default:
		return sdkTypeComposite
	}
}
