package openapi

import (
	"encoding/json"
	"strings"
)

// openAPIKeywords are the keywords OpenAPI adds to JSON Schema, which a
// tool's schema leaves out.
var openAPIKeywords = []string{"nullable", "discriminator", "readOnly", "writeOnly", "xml", "externalDocs", "deprecated"}

// exclusiveBounds maps OpenAPI 3.0's boolean exclusive bounds to the bound
// each one modifies.
var exclusiveBounds = [][2]string{{"exclusiveMinimum", "minimum"}, {"exclusiveMaximum", "maximum"}}

// convertKeywords are the keywords whose subschemas the conversion walks,
// in Python FastMCP's order.
var convertKeywords = []string{"properties", "$defs", "$definitions", "items", "additionalProperties", "allOf", "anyOf", "oneOf", "not"}

// A converter turns OpenAPI schemas into JSON Schema, as Python FastMCP's
// convert_openapi_schema_to_json_schema does: it drops OpenAPI's keywords,
// turns 3.0's nullable into a null type and its boolean exclusive bounds
// into numbers, turns oneOf into anyOf, and removes readOnly properties
// from requests and writeOnly properties from responses.
type converter struct {
	version         string
	removeReadOnly  bool
	removeWriteOnly bool
	// defs holds the unconverted definitions that a #/$defs/ reference
	// resolves against when deciding which properties to remove.
	defs *object
}

func (c converter) v30() bool { return strings.HasPrefix(c.version, "3.0") }

// convert returns schema as JSON Schema. A schema that needs no change is
// returned as it is.
func (c converter) convert(schema any) any {
	o, ok := schema.(*object)
	if !ok {
		return schema
	}
	return c.convertObject(o)
}

func (c converter) convertObject(o *object) *object {
	if c.defs == nil {
		if own, ok := o.obj("$defs"); ok {
			c.defs = own
		}
	}
	if !c.needsConversion(o) {
		return o
	}
	result := o.clone()
	if c.removeReadOnly || c.removeWriteOnly {
		result = c.filterByAccess(result)
	}
	if c.v30() {
		result = convertNullable(result)
		result = convertExclusiveBounds(result)
	}
	if result.has("oneOf") {
		result.set("anyOf", result.get("oneOf"))
		result.del("oneOf")
	}
	result = requireDiscriminatorProperty(result)
	for _, k := range openAPIKeywords {
		result.del(k)
	}
	for _, k := range convertKeywords {
		switch v := result.get(k).(type) {
		case *object:
			if k == "properties" || k == "$defs" || k == "$definitions" {
				result.set(k, mapObjects(v, c.convertObject))
			} else {
				result.set(k, c.convert(v))
			}
		case []any:
			if k == "allOf" || k == "anyOf" || k == "oneOf" {
				result.set(k, mapList(v, c.convertObject))
			}
		}
	}
	return result
}

func (c converter) needsConversion(o *object) bool {
	return hasOpenAPIKeywords(o) ||
		c.removeReadOnly && hasAccessProperty(o, "readOnly") ||
		c.removeWriteOnly && hasAccessProperty(o, "writeOnly") ||
		o.has("oneOf") ||
		c.defs.len() > 0 && (c.removeReadOnly || c.removeWriteOnly) ||
		c.needsRecursion(o)
}

func hasOpenAPIKeywords(o *object) bool {
	for _, k := range openAPIKeywords {
		if o.has(k) {
			return true
		}
	}
	for _, b := range exclusiveBounds {
		if _, ok := exclusiveFlag(o.get(b[0])); ok {
			return true
		}
	}
	return false
}

// exclusiveFlag reads a 3.0 exclusive bound's flag. Python FastMCP reads
// the document with pydantic, which takes 0 and 1 for false and true, as
// some generators write them.
func exclusiveFlag(v any) (flag, ok bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case json.Number:
		switch v {
		case "0":
			return false, true
		case "1":
			return true, true
		}
	}
	return false, false
}

// hasAccessProperty reports whether one of o's properties is marked with
// key, readOnly or writeOnly.
func hasAccessProperty(o *object, key string) bool {
	props, ok := o.obj("properties")
	if !ok {
		return false
	}
	for _, name := range props.keyList() {
		if p, ok := props.get(name).(*object); ok && p.truthy(key) {
			return true
		}
	}
	return false
}

// needsRecursion reports whether a subschema needs converting, checking
// each the way Python FastMCP's _needs_recursive_processing does.
func (c converter) needsRecursion(o *object) bool {
	for _, k := range convertKeywords {
		switch v := o.get(k).(type) {
		case *object:
			if k == "properties" || k == "$defs" || k == "$definitions" {
				for _, name := range v.keyList() {
					sub, ok := v.get(name).(*object)
					if ok && (hasOpenAPIKeywords(sub) || c.removeReadOnly && sub.truthy("readOnly") ||
						c.removeWriteOnly && sub.truthy("writeOnly") || sub.has("oneOf") || c.needsRecursion(sub)) {
						return true
					}
				}
			} else if c.subNeedsConversion(v) {
				return true
			}
		case []any:
			if k != "allOf" && k != "anyOf" && k != "oneOf" {
				continue
			}
			for _, item := range v {
				if sub, ok := item.(*object); ok && c.subNeedsConversion(sub) {
					return true
				}
			}
		}
	}
	return false
}

func (c converter) subNeedsConversion(sub *object) bool {
	return hasOpenAPIKeywords(sub) ||
		c.removeReadOnly && hasAccessProperty(sub, "readOnly") ||
		c.removeWriteOnly && hasAccessProperty(sub, "writeOnly") ||
		sub.has("oneOf") || c.needsRecursion(sub)
}

// convertExclusiveBounds turns {"minimum": 5, "exclusiveMinimum": true}
// into {"exclusiveMinimum": 5}, and drops a false flag.
func convertExclusiveBounds(o *object) *object {
	result := o.clone()
	for _, b := range exclusiveBounds {
		flag, ok := exclusiveFlag(result.get(b[0]))
		if !ok {
			continue
		}
		result.del(b[0])
		if flag && result.has(b[1]) {
			result.set(b[0], result.get(b[1]))
			result.del(b[1])
		}
	}
	return result
}

// convertNullable turns 3.0's nullable into a null type, or a null branch
// of a composition, and adds null to an enum.
func convertNullable(o *object) *object {
	if !o.has("nullable") {
		return o
	}
	result := o.without("nullable")
	if !truthy(o.get("nullable")) {
		return result
	}
	switch {
	case result.has("type"):
		switch t := result.get("type").(type) {
		case string:
			result.set("type", []any{t, "null"})
		case []any:
			if !containsValue(t, "null") {
				result.set("type", append(append([]any(nil), t...), "null"))
			}
		}
	case result.has("oneOf"):
		oneOf, _ := result.list("oneOf")
		result.del("oneOf")
		result.set("anyOf", append(append([]any(nil), oneOf...), objectOf("type", "null")))
	case result.has("anyOf"):
		anyOf, _ := result.list("anyOf")
		hasNull := false
		for _, item := range anyOf {
			if m, ok := item.(*object); ok && m.get("type") == "null" {
				hasNull = true
			}
		}
		if !hasNull {
			result.set("anyOf", append(append([]any(nil), anyOf...), objectOf("type", "null")))
		}
	case result.has("allOf"):
		allOf := result.get("allOf")
		result.del("allOf")
		result.set("anyOf", []any{objectOf("allOf", allOf), objectOf("type", "null")})
	}
	if enum, ok := result.list("enum"); ok && !containsNull(enum) {
		result.set("enum", append(append([]any(nil), enum...), nil))
	}
	return result
}

func containsNull(list []any) bool {
	for _, v := range list {
		if v == nil {
			return true
		}
	}
	return false
}

// requireDiscriminatorProperty adds the discriminator's property to the
// required list of each anyOf or oneOf variant, so the tag stays required
// once the discriminator keyword is dropped.
func requireDiscriminatorProperty(o *object) *object {
	d, ok := o.obj("discriminator")
	if !ok {
		return o
	}
	name, ok := d.str("propertyName")
	if !ok {
		return o
	}
	result := o.clone()
	for _, k := range []string{"anyOf", "oneOf"} {
		if variants, ok := result.list(k); ok {
			result.set(k, mapList(variants, func(v *object) *object { return requireProperty(v, name) }))
		}
	}
	return result
}

func requireProperty(o *object, name string) *object {
	switch required := o.get("required").(type) {
	case nil:
		c := o.clone()
		c.set("required", []any{name})
		return c
	case []any:
		if containsValue(required, name) {
			return o
		}
		c := o.clone()
		c.set("required", append(append([]any(nil), required...), name))
		return c
	}
	return o
}

// scopeSchemas returns schema and the schemas that describe the same
// instance through a #/$defs/ reference or an allOf member, visiting each
// reference once.
func (c converter) scopeSchemas(schema *object, seen map[string]bool) []*object {
	out := []*object{schema}
	if ref, ok := schema.str("$ref"); ok && strings.HasPrefix(ref, defsPrefix) && !seen[ref] {
		seen[ref] = true
		if target, ok := resolveDefinitionPointer(c.defs, strings.TrimPrefix(ref, defsPrefix)).(*object); ok {
			out = append(out, c.scopeSchemas(target, seen)...)
		}
	}
	if allOf, ok := schema.list("allOf"); ok {
		for _, m := range allOf {
			if o, ok := m.(*object); ok {
				out = append(out, c.scopeSchemas(o, seen)...)
			}
		}
	}
	return out
}

// filterByAccess removes the properties marked readOnly or writeOnly, as
// the converter is set to, from properties and required, in schema and in
// its inline allOf, anyOf, and oneOf members. A property counts when its
// own schema, its reference's target, or an allOf member of it is marked.
func (c converter) filterByAccess(schema *object) *object {
	var keys []string
	if c.removeReadOnly {
		keys = append(keys, "readOnly")
	}
	if c.removeWriteOnly {
		keys = append(keys, "writeOnly")
	}
	excluded := map[string]bool{}
	for _, scope := range c.scopeSchemas(schema, map[string]bool{}) {
		props, ok := scope.obj("properties")
		if !ok {
			continue
		}
		for _, name := range props.keyList() {
			prop, ok := props.get(name).(*object)
			if !ok {
				continue
			}
			for _, member := range c.scopeSchemas(prop, map[string]bool{}) {
				for _, k := range keys {
					if member.truthy(k) {
						excluded[name] = true
					}
				}
			}
		}
	}
	if len(excluded) == 0 {
		return schema
	}
	return dropPropertyNames(schema, excluded)
}

func dropPropertyNames(schema *object, names map[string]bool) *object {
	result := schema.clone()
	if props, ok := result.obj("properties"); ok {
		kept := newObject()
		for _, k := range props.keyList() {
			if !names[k] {
				kept.set(k, props.get(k))
			}
		}
		result.set("properties", kept)
	}
	if required, ok := result.list("required"); ok {
		var remaining []any
		for _, n := range required {
			if s, isString := n.(string); !isString || !names[s] {
				remaining = append(remaining, n)
			}
		}
		if len(remaining) > 0 {
			result.set("required", remaining)
		} else {
			result.del("required")
		}
	}
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		if members, ok := result.list(k); ok {
			result.set(k, mapList(members, func(m *object) *object { return dropPropertyNames(m, names) }))
		}
	}
	return result
}
