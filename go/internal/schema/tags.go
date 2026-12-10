package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// errDefaultInElement explains why a default tag is refused below an array
// or map: jsonschema-go's ApplyDefaults walks only object properties, so the
// default would be advertised but never filled in.
var errDefaultInElement = errors.New("a default inside an array item or map value is not applied, so it is not allowed")

// applyTags walks t next to s, the schema jsonschema-go built for it, and
// adds the default and enum tags of every struct field it reaches. It
// follows the same fields jsonschema-go does, so every field it visits has a
// property in s.
func applyTags(t reflect.Type, s *jsonschema.Schema, inElement bool) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Struct:
		for _, f := range reflect.VisibleFields(t) {
			name, ok := jsonName(f)
			if !ok {
				continue
			}
			if err := applyFieldTags(t, f, s, name, inElement); err != nil {
				return err
			}
			if err := applyTags(f.Type, s.Properties[name], inElement); err != nil {
				return err
			}
		}
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		return applyTags(t.Elem(), s.Items, true)
	case t.Kind() == reflect.Map:
		return applyTags(t.Elem(), s.AdditionalProperties, true)
	}
	return nil
}

// applyFieldTags sets the default and enum of the property for field f of
// struct t, whose schema is parent.
func applyFieldTags(t reflect.Type, f reflect.StructField, parent *jsonschema.Schema, name string, inElement bool) error {
	prop := parent.Properties[name]
	if tag, ok := f.Tag.Lookup("enum"); ok {
		for part := range strings.SplitSeq(tag, ",") {
			v, err := tagValue(prop, part)
			if err != nil {
				return fmt.Errorf("field %s.%s: enum value %q: %w", t.Name(), f.Name, part, err)
			}
			prop.Enum = append(prop.Enum, v)
		}
	}
	tag, ok := f.Tag.Lookup("default")
	if !ok {
		return nil
	}
	if inElement {
		return fmt.Errorf("field %s.%s: %w", t.Name(), f.Name, errDefaultInElement)
	}
	v, err := tagValue(prop, tag)
	if err == nil {
		prop.Default, err = json.Marshal(v)
	}
	if err != nil {
		return fmt.Errorf("field %s.%s: default %q: %w", t.Name(), f.Name, tag, err)
	}
	// jsonschema-go's ApplyDefaults skips required properties, so a default
	// on a required property would never be used and the call would fail.
	parent.Required = slices.DeleteFunc(parent.Required, func(r string) bool { return r == name })
	return nil
}

// tagValue reads a tag value as the string itself when prop is a string
// schema, and as JSON otherwise.
func tagValue(prop *jsonschema.Schema, tag string) (any, error) {
	if prop.Type == "string" || slices.Contains(prop.Types, "string") {
		return tag, nil
	}
	var v any
	err := json.Unmarshal([]byte(tag), &v)
	return v, err
}

// jsonName returns the property name jsonschema-go gives f, and false for a
// field it leaves out. jsonschema-go skips embedded fields themselves and
// lists the fields they promote, which reflect.VisibleFields also returns.
func jsonName(f reflect.StructField) (string, bool) {
	if !f.IsExported() || f.Anonymous {
		return "", false
	}
	tag, hasTag := f.Tag.Lookup("json")
	name, _, hasOptions := strings.Cut(tag, ",")
	switch {
	case !hasTag:
		return f.Name, true
	case name == "-" && !hasOptions:
		return "", false
	case name == "":
		return f.Name, true
	}
	return name, true
}
