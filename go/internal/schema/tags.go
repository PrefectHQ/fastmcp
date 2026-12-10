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

// errHeaderInElement explains why an mcpheader tag is refused below an array
// or map: the spec allows x-mcp-header only on properties reached from the
// schema root through "properties" alone, so clients reject the tool
// otherwise.
var errHeaderInElement = errors.New("mcpheader is not allowed inside an array item or map value")

// headerKeyword is the schema keyword the mcpheader tag sets.
const headerKeyword = "x-mcp-header"

// applyTags walks t next to s, the schema jsonschema-go built for it, and
// adds the default, enum, and mcpheader tags of every struct field it
// reaches. It follows the same fields jsonschema-go does, so every field it
// visits has a property in s. headers maps each mcpheader name, in lower
// case, to the first name written, so it can find repeats.
func applyTags(t reflect.Type, s *jsonschema.Schema, inElement bool, headers map[string]string) error {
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
			if err := applyFieldTags(t, f, s, name, inElement, headers); err != nil {
				return err
			}
			if err := applyTags(f.Type, s.Properties[name], inElement, headers); err != nil {
				return err
			}
		}
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		return applyTags(t.Elem(), s.Items, true, headers)
	case t.Kind() == reflect.Map:
		return applyTags(t.Elem(), s.AdditionalProperties, true, headers)
	}
	return nil
}

// applyFieldTags sets the default, enum, and x-mcp-header of the property
// for field f of struct t, whose schema is parent.
func applyFieldTags(t reflect.Type, f reflect.StructField, parent *jsonschema.Schema, name string, inElement bool, headers map[string]string) error {
	prop := parent.Properties[name]
	if err := applyHeaderTag(t, f, prop, inElement, headers); err != nil {
		return err
	}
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

// applyHeaderTag sets x-mcp-header on prop from the mcpheader tag of f. It
// refuses what the spec makes invalid (server/tools.mdx, "x-mcp-header"),
// because a client must drop a tool that carries such an annotation.
func applyHeaderTag(t reflect.Type, f reflect.StructField, prop *jsonschema.Schema, inElement bool, headers map[string]string) error {
	header, ok := f.Tag.Lookup("mcpheader")
	if !ok {
		return nil
	}
	fail := func(err error) error { return fmt.Errorf("field %s.%s: %w", t.Name(), f.Name, err) }
	if inElement {
		return fail(errHeaderInElement)
	}
	if !slices.Contains([]string{"string", "integer", "boolean"}, prop.Type) {
		const need = "mcpheader needs a string, integer, or boolean property"
		if prop.Type == "" && prop.Types == nil {
			return fail(errors.New(need + ", and this property has no single type"))
		}
		return fail(fmt.Errorf("%s, not %s", need, typeName(prop)))
	}
	if !isToken(header) {
		return fail(fmt.Errorf("mcpheader name %q is not an HTTP field-name token", header))
	}
	lower := strings.ToLower(header)
	if first, repeated := headers[lower]; repeated {
		return fail(fmt.Errorf("mcpheader name %q repeats %q from another property, and names are compared without case", header, first))
	}
	headers[lower] = header
	if prop.Extra == nil {
		prop.Extra = map[string]any{}
	}
	prop.Extra[headerKeyword] = header
	return nil
}

// typeName describes the type of prop for an error message.
func typeName(prop *jsonschema.Schema) string {
	if prop.Type != "" {
		return prop.Type
	}
	types, _ := json.Marshal(prop.Types)
	return string(types)
}

// isToken reports whether s is one or more characters of RFC 9110's tchar:
// ASCII letters and digits and the symbols !#$%&'*+-.^_`|~.
func isToken(s string) bool {
	return s != "" && !strings.ContainsFunc(s, isNotTokenChar)
}

func isNotTokenChar(r rune) bool {
	letterOrDigit := r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
	return !letterOrDigit && !strings.ContainsRune("!#$%&'*+-.^_`|~", r)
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
