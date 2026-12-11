package transform

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// propertyOrder returns the names of the properties of schema, an
// object, in the order the schema lists them, which models and form UIs
// read.
func propertyOrder(schema any) []string {
	raw, _ := json.Marshal(schema)
	dec := json.NewDecoder(bytes.NewReader(raw))
	_, _ = dec.Token() // the object's opening brace
	for dec.More() {
		key, _ := dec.Token()
		var value json.RawMessage
		_ = dec.Decode(&value)
		if key == "properties" {
			return keysOf(value)
		}
	}
	return nil
}

// keysOf returns the keys of the JSON object raw in order, and none when
// raw is not an object.
func keysOf(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, _ := dec.Token(); t != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		key, _ := dec.Token()
		name, _ := key.(string) // an object's keys are strings
		keys = append(keys, name)
		var skip json.RawMessage
		_ = dec.Decode(&skip)
	}
	return keys
}

// orderedSchema returns schema as JSON with its keys in the order a tool's
// own schema has them, and its properties in order.
func orderedSchema(schema map[string]any, order []string) json.RawMessage {
	var buf bytes.Buffer
	write := func(key string, value []byte) {
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('{')
	write("type", []byte(`"object"`))
	var props bytes.Buffer
	props.WriteByte('{')
	properties, _ := schema["properties"].(map[string]any)
	for i, name := range order {
		if i > 0 {
			props.WriteByte(',')
		}
		key, _ := json.Marshal(name)
		value, _ := json.Marshal(properties[name])
		props.Write(key)
		props.WriteByte(':')
		props.Write(value)
	}
	props.WriteByte('}')
	write("properties", props.Bytes())
	required, _ := json.Marshal(schema["required"])
	write("required", required)
	write("additionalProperties", []byte("false"))
	if defs, ok := schema["$defs"]; ok {
		raw, _ := json.Marshal(defs)
		write("$defs", raw)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// usedDefs returns the definitions in defs that props refer to, directly
// or through other definitions, as Python's compress_schema prunes them,
// so that a hidden argument's types do not stay behind.
func usedDefs(props, defs map[string]any) map[string]any {
	if len(defs) == 0 {
		return nil
	}
	used := map[string]any{}
	pending := refs(props)
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		def, ok := defs[name]
		if _, seen := used[name]; seen || !ok {
			continue
		}
		used[name] = def
		pending = append(pending, refs(def)...)
	}
	return used
}

// refs returns the names of the definitions that v refers to with a
// "#/$defs/" reference.
func refs(v any) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			if name, found := strings.CutPrefix(ref, "#/$defs/"); found {
				out = append(out, name)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			out = append(out, refs(v[key])...)
		}
	case []any:
		for _, item := range v {
			out = append(out, refs(item)...)
		}
	}
	return out
}
