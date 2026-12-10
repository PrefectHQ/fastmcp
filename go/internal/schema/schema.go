// Package schema builds JSON schemas from Go types and checks arguments
// against them.
//
// [For] reads three struct tags on top of what jsonschema-go reads:
//
//   - `jsonschema:"..."` is the property's description (read by jsonschema-go).
//   - `default:"..."` is the property's default value. A property with a
//     default is optional, because [Schema.Apply] fills it in.
//   - `enum:"a,b"` lists the allowed values, separated by commas.
//   - `mcpheader:"Region"` sets the property's x-mcp-header, so Streamable
//     HTTP clients send its value in an Mcp-Param-Region header and the
//     server checks that the header matches the argument. The property
//     must be a string, integer, or boolean, the name must be an HTTP
//     field-name token that no other property repeats (compared without
//     case), and the property cannot be inside an array item or map value.
//
// A tag value on a property whose schema type is "string" is taken as the
// string itself. Any other tag value is parsed as JSON, so `default:"10"` on
// an int is the number 10, and `default:"[\"a\"]"` on a []string is a list.
package schema

import (
	"errors"
	"reflect"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

// Schema is a JSON schema together with its resolved form, which validates
// values against it.
type Schema struct {
	schema   *jsonschema.Schema
	resolved *jsonschema.Resolved
}

// For builds the schema for T from its struct fields and tags.
func For[T any]() (*Schema, error) {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		return nil, err
	}
	if err := applyTags(reflect.TypeFor[T](), s, false, map[string]string{}); err != nil {
		return nil, err
	}
	return resolve(s)
}

// From wraps a schema written by hand. It copies s, so later changes to s
// have no effect.
func From(s *jsonschema.Schema) (*Schema, error) {
	if s == nil {
		return nil, errors.New("schema is nil")
	}
	return resolve(s.CloneSchemas())
}

// resolve checks every default against the schema it belongs to, so a bad
// default tag fails when the schema is built rather than on a call.
func resolve(s *jsonschema.Schema) (*Schema, error) {
	resolved, err := s.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return nil, err
	}
	return &Schema{schema: s, resolved: resolved}, nil
}

// JSON returns a copy of the schema. The copy is safe to change, because the
// schema that [Schema.Apply] validates against must not change after it is
// resolved.
func (s *Schema) JSON() *jsonschema.Schema {
	return s.schema.CloneSchemas()
}

// IsObject reports whether the schema's type is "object". A pointer type's
// schema has the types "null" and "object", so it is not an object.
func (s *Schema) IsObject() bool {
	return s.schema.Type == "object"
}

// IsFlat reports whether the schema is an object with at least one property
// and every property has a single primitive type: string, number, integer,
// or boolean. Elicitation accepts only schemas of this shape.
func (s *Schema) IsFlat() bool {
	if !s.IsObject() || len(s.schema.Properties) == 0 {
		return false
	}
	for _, prop := range s.schema.Properties {
		if !slices.Contains(primitiveTypes, prop.Type) {
			return false
		}
	}
	return true
}

var primitiveTypes = []string{"string", "number", "integer", "boolean"}
