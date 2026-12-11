package openapi

import (
	"net/url"
	"strings"
)

// schemaMapKeywords hold a map of subschemas, by name.
var schemaMapKeywords = []string{"properties", "patternProperties", "dependentSchemas"}

// schemaListKeywords hold a list of subschemas.
var schemaListKeywords = []string{"allOf", "anyOf", "oneOf", "prefixItems"}

// schemaKeywords hold one subschema.
var schemaKeywords = []string{
	"items", "additionalProperties", "not", "if", "then", "else", "contains",
	"propertyNames", "contentSchema", "unevaluatedItems", "unevaluatedProperties",
}

// modelKeywords hold an object that openapi-pydantic models, and so drops
// nulls from, though it is not a schema.
var modelKeywords = []string{"discriminator", "xml", "externalDocs"}

// dropNulls returns a copy of schema without the keys whose value is
// null, in the schema and in each subschema, as openapi-pydantic's
// model_dump(exclude_none=True) leaves them out. Values that the model
// holds as plain data, such as a default or an example, keep their nulls.
func dropNulls(schema *object) *object {
	out := newObject()
	for _, k := range schema.keyList() {
		v := schema.get(k)
		if v == nil {
			continue
		}
		out.set(k, v)
	}
	for _, k := range schemaMapKeywords {
		if m, ok := out.obj(k); ok {
			out.set(k, mapObjects(m, dropNulls))
		}
	}
	for _, k := range schemaListKeywords {
		if list, ok := out.list(k); ok {
			out.set(k, mapList(list, dropNulls))
		}
	}
	for _, k := range append(append([]string(nil), schemaKeywords...), modelKeywords...) {
		if o, ok := out.obj(k); ok {
			out.set(k, dropNulls(o))
		}
	}
	return out
}

// mapObjects applies fn to each object value of m, in a copy.
func mapObjects(m *object, fn func(*object) *object) *object {
	out := newObject()
	for _, k := range m.keyList() {
		if o, ok := m.get(k).(*object); ok {
			out.set(k, fn(o))
		} else {
			out.set(k, m.get(k))
		}
	}
	return out
}

// mapList applies fn to each object of list, in a copy.
func mapList(list []any, fn func(*object) *object) []any {
	out := make([]any, len(list))
	for i, item := range list {
		if o, ok := item.(*object); ok {
			out[i] = fn(o)
		} else {
			out[i] = item
		}
	}
	return out
}

const (
	componentsPrefix = "#/components/schemas/"
	defsPrefix       = "#/$defs/"
)

// replaceRefsWithDefs returns a copy of schema whose references into
// #/components/schemas/ point into #/$defs/ instead, which is where a
// tool's schema carries the definitions it needs. It is Python FastMCP's
// _replace_ref_with_defs.
func replaceRefsWithDefs(info *object) *object {
	schema := info.clone()
	if ref, ok := schema.str("$ref"); ok && strings.HasPrefix(ref, componentsPrefix) {
		schema.set("$ref", defsPrefix+strings.TrimPrefix(ref, componentsPrefix))
	}
	if props, ok := schema.obj("properties"); ok && props.len() > 0 {
		if props.has("$ref") {
			schema.set("properties", replaceRefsWithDefs(props))
		} else {
			schema.set("properties", mapObjects(props, replaceRefsWithDefs))
		}
	}
	if items, ok := schema.obj("items"); ok && items.len() > 0 {
		schema.set("items", replaceRefsWithDefs(items))
	}
	for _, k := range schemaListKeywords {
		if list, ok := schema.list(k); ok {
			schema.set(k, mapList(list, replaceRefsWithDefs))
		}
	}
	if extra, ok := schema.obj("additionalProperties"); ok && extra.len() > 0 {
		schema.set("additionalProperties", replaceRefsWithDefs(extra))
	}
	for _, k := range schemaKeywords[2:] {
		if o, ok := schema.obj(k); ok {
			schema.set(k, replaceRefsWithDefs(o))
		}
	}
	for _, k := range schemaMapKeywords[1:] {
		if m, ok := schema.obj(k); ok {
			schema.set(k, mapObjects(m, replaceRefsWithDefs))
		}
	}
	return schema
}

// refComponentName returns the name of the definition a local reference
// points into, under #/$defs/ or #/components/schemas/, decoded, and ""
// when it names none. "#/$defs/Pet/properties/status" needs Pet.
func refComponentName(ref string) string {
	if !strings.HasPrefix(ref, "#/") {
		return ""
	}
	fragment := strings.TrimLeft(ref[1:], "/")
	if s, err := url.PathUnescape(fragment); err == nil {
		fragment = s
	}
	parts := strings.Split(fragment, "/")
	for _, root := range [][]string{{"$defs"}, {"components", "schemas"}} {
		n := len(root)
		if len(parts) > n && strings.Join(parts[:n], "/") == strings.Join(root, "/") && parts[n] != "" {
			return strings.ReplaceAll(strings.ReplaceAll(parts[n], "~1", "/"), "~0", "~")
		}
	}
	return ""
}

// resolveDefinitionPointer looks up pointer, the part of a #/$defs/...
// reference after #/$defs/, in defs, and returns nil when a segment is
// missing. The pointer may continue into a definition, as in
// Pet/properties/status.
func resolveDefinitionPointer(defs *object, pointer string) any {
	v, _ := defs.pointer(pointer)
	return v
}

// listIndex parses key as an index into a list of length n.
func listIndex(key string, n int) (int, bool) {
	if key == "" {
		return 0, false
	}
	i := 0
	for _, r := range key {
		if r < '0' || r > '9' {
			return 0, false
		}
		i = i*10 + int(r-'0')
		if i >= n {
			return 0, false
		}
	}
	return i, true
}
