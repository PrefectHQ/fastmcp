package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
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

// applyFieldTags sets the default, enum, constraint, and x-mcp-header of the property
// for field f of struct t, whose schema is parent.
func applyFieldTags(t reflect.Type, f reflect.StructField, parent *jsonschema.Schema, name string, inElement bool, headers map[string]string) error {
	prop := parent.Properties[name]
	if err := applyHeaderTag(t, f, prop, inElement, headers); err != nil {
		return err
	}
	if err := applyEnumTags(f, prop); err != nil {
		return fmt.Errorf("field %s.%s: %w", t.Name(), f.Name, err)
	}
	if err := applyConstraintTags(f, prop); err != nil {
		return fmt.Errorf("field %s.%s: %w", t.Name(), f.Name, err)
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

// isType reports whether prop's schema allows the JSON type name, whether it
// is written as one type or as a list that includes it, like the
// ["null", "array"] jsonschema-go gives a slice.
func isType(prop *jsonschema.Schema, name string) bool {
	return prop.Type == name || slices.Contains(prop.Types, name)
}

// applyEnumTags sets the allowed values from the enum tag, and their
// display names from the enumtitles tag.
//
// On a slice, the values go on the items, so the property is a multi-select
// list. Without titles that is {"items": {"type": "string", "enum": [...]}}
// and with titles it is {"items": {"anyOf": [{"const": ..., "title": ...}]}}.
// On any other property, titles turn the enum into
// {"type": "string", "oneOf": [{"const": ..., "title": ...}]}. These are the
// shapes that SEP-1330 gives elicitation forms for titled and multi-select
// choices.
func applyEnumTags(f reflect.StructField, prop *jsonschema.Schema) error {
	tag, ok := f.Tag.Lookup("enum")
	titlesTag, titled := f.Tag.Lookup("enumtitles")
	if !ok {
		if titled {
			return errors.New("enumtitles needs an enum tag")
		}
		return nil
	}
	target, multi := prop, isType(prop, "array")
	if multi {
		target = prop.Items
	}
	var values []any
	for part := range strings.SplitSeq(tag, ",") {
		v, err := tagValue(target, part)
		if err != nil {
			return fmt.Errorf("enum value %q: %w", part, err)
		}
		values = append(values, v)
	}
	if !titled {
		target.Enum = values
		return nil
	}
	titles := strings.Split(titlesTag, ",")
	switch {
	case !isType(target, "string"):
		return errors.New("enumtitles needs string values")
	case len(titles) != len(values):
		return fmt.Errorf("enumtitles has %d titles for %d enum values", len(titles), len(values))
	}
	choices := make([]*jsonschema.Schema, len(values))
	for i, v := range values {
		choices[i] = &jsonschema.Schema{Const: &v, Title: titles[i]}
	}
	if multi {
		prop.Items = &jsonschema.Schema{AnyOf: choices}
	} else {
		prop.OneOf = choices
	}
	return nil
}

// constraintTags are the tags that set a validation keyword, each with the
// JSON types the keyword applies to and a function that sets it from the
// tag's text. A keyword on a property of another type would have no effect,
// so the tag is refused instead.
var constraintTags = []struct {
	tag   string
	types []string
	set   func(prop *jsonschema.Schema, text string) error
}{
	{"format", []string{"string"}, func(p *jsonschema.Schema, text string) error { p.Format = text; return nil }},
	{"minlength", []string{"string"}, intKeyword(func(p *jsonschema.Schema, n *int) { p.MinLength = n })},
	{"maxlength", []string{"string"}, intKeyword(func(p *jsonschema.Schema, n *int) { p.MaxLength = n })},
	{"minimum", []string{"integer", "number"}, numberKeyword(func(p *jsonschema.Schema, n *float64) { p.Minimum = n })},
	{"maximum", []string{"integer", "number"}, numberKeyword(func(p *jsonschema.Schema, n *float64) { p.Maximum = n })},
	{"minitems", []string{"array"}, intKeyword(func(p *jsonschema.Schema, n *int) { p.MinItems = n })},
	{"maxitems", []string{"array"}, intKeyword(func(p *jsonschema.Schema, n *int) { p.MaxItems = n })},
}

func intKeyword(set func(*jsonschema.Schema, *int)) func(*jsonschema.Schema, string) error {
	return func(p *jsonschema.Schema, text string) error {
		n, err := strconv.Atoi(text)
		if err == nil {
			set(p, &n)
		}
		return err
	}
}

func numberKeyword(set func(*jsonschema.Schema, *float64)) func(*jsonschema.Schema, string) error {
	return func(p *jsonschema.Schema, text string) error {
		n, err := strconv.ParseFloat(text, 64)
		if err == nil {
			set(p, &n)
		}
		return err
	}
}

// applyConstraintTags sets format, minlength, maxlength, minimum, maximum,
// minitems, and maxitems from the tags of f.
func applyConstraintTags(f reflect.StructField, prop *jsonschema.Schema) error {
	for _, c := range constraintTags {
		text, ok := f.Tag.Lookup(c.tag)
		if !ok {
			continue
		}
		if !slices.ContainsFunc(c.types, func(name string) bool { return isType(prop, name) }) {
			return fmt.Errorf("%s needs a property of type %s", c.tag, strings.Join(c.types, " or "))
		}
		if err := c.set(prop, text); err != nil {
			return fmt.Errorf("%s %q: %w", c.tag, text, err)
		}
	}
	return nil
}
