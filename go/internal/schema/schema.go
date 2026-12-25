// Package schema builds JSON schemas from Go types and checks arguments
// against them.
//
// [For] reads three struct tags on top of what jsonschema-go reads:
//
//   - `jsonschema:"..."` is the property's description (read by jsonschema-go).
//   - `default:"..."` is the property's default value. A property with a
//     default is optional, because [Schema.Apply] fills it in.
//   - `enum:"a,b"` lists the allowed values, separated by commas. On a
//     slice it lists the allowed values of each item.
//   - `enumtitles:"A,B"` names each `enum` value for the user. On a string it
//     turns the enum into a oneOf of const and title; on a slice, the items
//     into an anyOf of const and title.
//   - `format`, `minlength`, `maxlength`, `minimum`, `maximum`, `minitems`,
//     and `maxitems` set the JSON schema keyword of the same name.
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
	"fmt"
	"maps"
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
	s, err := build[T]()
	if err != nil {
		return nil, err
	}
	return resolve(s)
}

// ForInput builds the schema for T as arguments a caller sends. It differs
// from [For] in one way: a slice is {"type": "array"} and not
// {"type": ["null", "array"]}, at any depth. jsonschema-go allows null
// because a nil slice encodes as null, which matters only for what a tool
// returns. A pointer to a slice still allows null.
func ForInput[T any]() (*Schema, error) {
	s, err := build[T]()
	if err != nil {
		return nil, err
	}
	requireArrays(reflect.TypeFor[T](), s)
	return resolve(s)
}

// requireArrays walks t next to its schema s, as [applyTags] does, and
// drops null from the type of every slice.
func requireArrays(t reflect.Type, s *jsonschema.Schema) {
	if t.Kind() == reflect.Slice && isType(s, "array") {
		s.Type, s.Types = "array", nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Struct:
		for _, f := range reflect.VisibleFields(t) {
			if name, ok := jsonName(f); ok {
				requireArrays(f.Type, s.Properties[name])
			}
		}
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		requireArrays(t.Elem(), s.Items)
	case t.Kind() == reflect.Map:
		requireArrays(t.Elem(), s.AdditionalProperties)
	}
}

// ForForm builds the schema for T as an elicitation form. It differs from
// [For] in one way: a slice is {"type": "array"} and not
// {"type": ["null", "array"]}, because a form field has no null value, so a
// multi-select list is never null.
func ForForm[T any]() (*Schema, error) {
	s, err := build[T]()
	if err != nil {
		return nil, err
	}
	for _, prop := range s.Properties {
		if isType(prop, "array") && prop.Type == "" {
			prop.Types = nil
			prop.Type = "array"
		}
	}
	if err := checkForm(s); err != nil {
		return nil, err
	}
	return resolve(s)
}

// formFormats are the string formats the protocol allows in a form.
var formFormats = []string{"email", "uri", "date", "date-time"}

// checkForm refuses what a client would refuse in a form: a format outside
// formFormats, a range that is empty or negative, and an enum of anything but
// strings. Failing here puts the mistake in the server's own call, where the
// programmer sees it, instead of in the client's rejection of every request.
func checkForm(s *jsonschema.Schema) error {
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		prop := s.Properties[name]
		fail := func(format string, args ...any) error {
			return fmt.Errorf("property %q %s", name, fmt.Sprintf(format, args...))
		}
		switch {
		case prop.Format != "" && !slices.Contains(formFormats, prop.Format):
			return fail("has format %q; a form allows only %s", prop.Format, "email, uri, date, and date-time")
		case len(prop.Enum) > 0 && prop.Type != "string":
			return fail("has an enum but is not a string; a form allows enums of strings only")
		case prop.MinLength != nil && *prop.MinLength < 0:
			return fail("has a negative minLength")
		case prop.MinItems != nil && *prop.MinItems < 0:
			return fail("has a negative minItems")
		case prop.Minimum != nil && prop.Maximum != nil && *prop.Minimum > *prop.Maximum:
			return fail("has minimum %v above maximum %v", *prop.Minimum, *prop.Maximum)
		case prop.MinLength != nil && prop.MaxLength != nil && *prop.MinLength > *prop.MaxLength:
			return fail("has minLength %d above maxLength %d", *prop.MinLength, *prop.MaxLength)
		case prop.MinItems != nil && prop.MaxItems != nil && *prop.MinItems > *prop.MaxItems:
			return fail("has minItems %d above maxItems %d", *prop.MinItems, *prop.MaxItems)
		}
	}
	return nil
}

func build[T any]() (*jsonschema.Schema, error) {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		return nil, err
	}
	if err := applyTags(reflect.TypeFor[T](), s, false, map[string]string{}); err != nil {
		return nil, err
	}
	applyDescriptions(reflect.TypeFor[T](), s)
	return s, nil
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
// and every property has a single primitive type (string, number, integer,
// or boolean) or is a multi-select list: an array whose items are strings
// from a fixed set. Elicitation accepts only schemas of this shape.
func (s *Schema) IsFlat() bool {
	if !s.IsObject() || len(s.schema.Properties) == 0 {
		return false
	}
	for _, prop := range s.schema.Properties {
		if !slices.Contains(primitiveTypes, prop.Type) && !isMultiSelect(prop) {
			return false
		}
	}
	return true
}

// isMultiSelect reports whether prop is an array of strings from a fixed
// set, listed with enum or with anyOf and const.
func isMultiSelect(prop *jsonschema.Schema) bool {
	if prop.Type != "array" || prop.Items == nil {
		return false
	}
	items := prop.Items
	if items.Type == "string" && len(items.Enum) > 0 {
		return true
	}
	return len(items.AnyOf) > 0 && !slices.ContainsFunc(items.AnyOf, func(c *jsonschema.Schema) bool { return c.Const == nil })
}

var primitiveTypes = []string{"string", "number", "integer", "boolean"}
