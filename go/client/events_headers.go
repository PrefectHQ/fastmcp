package client

import (
	"fmt"
	"regexp"
	"strings"
)

// The x-mcp-header rules follow Python FastMCP's, which follow the
// specification: an annotation must sit on a property reached from the
// schema's root through properties alone, name an RFC 9110 token, be on a
// string, integer, or boolean property, and be unique, ignoring case.

const xMCPHeader = "x-mcp-header"

var (
	rfc9110Token        = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
	headerScalarTypes   = map[string]bool{"string": true, "integer": true, "boolean": true}
	singleSubschemaKeys = map[string]bool{
		"items": true, "contains": true, "unevaluatedItems": true, "additionalProperties": true,
		"propertyNames": true, "unevaluatedProperties": true, "not": true, "if": true,
		"then": true, "else": true, "contentSchema": true,
	}
	listSubschemaKeys = map[string]bool{"allOf": true, "anyOf": true, "oneOf": true, "prefixItems": true}
	mapSubschemaKeys  = map[string]bool{"patternProperties": true, "dependentSchemas": true, "$defs": true, "definitions": true}
)

// A schemaPosition is one schema in a JSON Schema. path is the chain of
// properties keys from the root, and chained says whether only properties
// keys lead there.
type schemaPosition struct {
	path    []string
	chained bool
	schema  map[string]any
}

// schemaPositions returns every schema position in root, entering the
// JSON Schema 2020-12 applicators and nothing else.
func schemaPositions(root any) []schemaPosition {
	var out []schemaPosition
	type item struct {
		path    []string
		chained bool
		node    any
	}
	stack := []item{{nil, true, root}}
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		schema, ok := it.node.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, schemaPosition{it.path, it.chained, schema})
		for key, value := range schema {
			switch {
			case key == "properties":
				props, _ := value.(map[string]any)
				for name, sub := range props {
					stack = append(stack, item{append(append([]string(nil), it.path...), name), it.chained, sub})
				}
			case singleSubschemaKeys[key]:
				stack = append(stack, item{nil, false, value})
			case listSubschemaKeys[key]:
				subs, _ := value.([]any)
				for _, sub := range subs {
					stack = append(stack, item{nil, false, sub})
				}
			case mapSubschemaKeys[key]:
				subs, _ := value.(map[string]any)
				for _, sub := range subs {
					stack = append(stack, item{nil, false, sub})
				}
			}
		}
	}
	return out
}

// invalidHeaderAnnotation returns why an x-mcp-header annotation in schema
// breaks the rules, or "" when every one keeps them.
func invalidHeaderAnnotation(schema map[string]any) string {
	seen := map[string]string{}
	for _, pos := range schemaPositions(schema) {
		header, ok := pos.schema[xMCPHeader]
		if !ok {
			continue
		}
		if !pos.chained || len(pos.path) == 0 {
			return xMCPHeader + " found at a schema position not reachable via a pure `properties` chain"
		}
		where := strings.Join(pos.path, ".")
		token, ok := header.(string)
		if !ok {
			return fmt.Sprintf("property %q: %s must be a string", where, xMCPHeader)
		}
		if !rfc9110Token.MatchString(token) {
			return fmt.Sprintf("property %q: %s %q is not an RFC 9110 token", where, xMCPHeader, token)
		}
		if kind, _ := pos.schema["type"].(string); !headerScalarTypes[kind] {
			return fmt.Sprintf("property %q: %s is only permitted on integer/string/boolean properties", where, xMCPHeader)
		}
		lower := strings.ToLower(token)
		if other, dup := seen[lower]; dup {
			return fmt.Sprintf("%s %q on property %q duplicates property %q", xMCPHeader, token, where, other)
		}
		seen[lower] = where
	}
	return ""
}

// paramHeaderMap returns the arguments of schema that travel in Mcp-Param
// headers. Call it only on a schema that invalidHeaderAnnotation accepts.
func paramHeaderMap(schema map[string]any) []paramHeader {
	var out []paramHeader
	for _, pos := range schemaPositions(schema) {
		if token, ok := pos.schema[xMCPHeader].(string); ok && pos.chained && len(pos.path) > 0 {
			out = append(out, paramHeader{pos.path, token})
		}
	}
	return out
}
