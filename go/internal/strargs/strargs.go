// Package strargs decodes string-valued arguments, which is how MCP sends
// prompt arguments and resource template variables, into a struct.
//
// Fields are named by their `json` tag, and a `jsonschema:"..."` tag is the
// description, as in tool argument structs. A field is required unless its
// `json` tag has omitempty or omitzero, or it has a `default:"..."` tag.
//
// A field whose type is a string, or implements [encoding.TextUnmarshaler]
// as time.Time does, takes the argument as it is. Any other field decodes
// the argument as JSON, so "3" is the number 3 and `["a","b"]` is a list.
// A default tag is read the same way.
package strargs

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Field describes one argument.
type Field struct {
	Name, Description string
	Required          bool
	// Index is the field's index sequence, for reflect.Value.FieldByIndex.
	Index []int
}

// Fields lists the arguments of struct T in field order.
func Fields[T any]() ([]Field, error) {
	fs, err := fieldsOf(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	out := make([]Field, len(fs))
	for i, f := range fs {
		out[i] = f.Field
	}
	return out, nil
}

// Decode builds a T from values. A missing argument with a default tag gets
// the default. Keys that name no field are ignored, as FastMCP's Python
// prompts ignore them.
func Decode[T any](values map[string]string) (T, error) {
	var out T
	fs, err := fieldsOf(reflect.TypeFor[T]())
	if err != nil {
		return out, err
	}
	v := reflect.ValueOf(&out).Elem()
	var missing []string
	for _, f := range fs {
		s, ok := values[f.Name]
		if !ok && f.hasDefault {
			s, ok = f.defaultValue, true
		}
		if !ok {
			if f.Required {
				missing = append(missing, f.Name)
			}
			continue
		}
		dst := v.FieldByIndex(f.Index)
		if err := decodeValue(dst, s); err != nil {
			return out, argumentError(f.Name, dst.Type(), s, err)
		}
	}
	switch len(missing) {
	case 0:
		return out, nil
	case 1:
		return out, fmt.Errorf("invalid arguments: %q is required", missing[0])
	}
	quoted := make([]string, len(missing))
	for i, m := range missing {
		quoted[i] = strconv.Quote(m)
	}
	return out, fmt.Errorf("invalid arguments: %s are required", strings.Join(quoted, ", "))
}

// argumentError describes why the value s of argument name did not decode
// into a field of type t. The model that sent s reads it, so a value that
// is not the JSON the field needs gets the type it should have been
// instead of the JSON decoder's message.
func argumentError(name string, t reflect.Type, s string, err error) error {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		return fmt.Errorf("invalid arguments: %q must be %s, not %q", name, expected(t), s)
	}
	return fmt.Errorf("invalid arguments: %q: %w", name, err)
}

// expected names the JSON value a field of type t decodes from. A sized
// integer includes its range, because a value outside it fails to decode
// as well.
func expected(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int64:
		return "an integer"
	case reflect.Int8, reflect.Int16, reflect.Int32:
		limit := int64(1) << (t.Bits() - 1)
		return fmt.Sprintf("an integer from %d to %d", -limit, limit-1)
	case reflect.Uint, reflect.Uint64, reflect.Uintptr:
		return "an integer of at least 0"
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return fmt.Sprintf("an integer from 0 to %d", uint64(1)<<t.Bits()-1)
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Bool:
		return "true or false"
	case reflect.Slice, reflect.Array:
		return "a JSON array"
	case reflect.Map, reflect.Struct:
		return "a JSON object"
	case reflect.Interface, reflect.String, reflect.Pointer, reflect.Complex64, reflect.Complex128,
		reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Invalid:
	}
	// An interface field takes any JSON value. The other kinds do not
	// decode from JSON at all or, like strings, never reach the decoder.
	return "JSON"
}

type field struct {
	Field
	hasDefault   bool
	defaultValue string
}

var errEmbeddedPointer = errors.New("an embedded pointer is not supported")

// fieldsOf lists the fields of t that jsonschema-go would make properties,
// so prompt and template arguments follow the same naming rules as tool
// arguments. It decodes every default tag once, so a bad one fails at
// registration.
func fieldsOf(t reflect.Type) ([]field, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("arguments type %s is not a struct", t)
	}
	var out []field
	for _, sf := range reflect.VisibleFields(t) {
		if sf.Anonymous && sf.Type.Kind() == reflect.Pointer {
			return nil, fmt.Errorf("field %s.%s: %w", t.Name(), sf.Name, errEmbeddedPointer)
		}
		name, options, ok := jsonName(sf)
		if !ok {
			continue
		}
		f := field{
			Field: Field{Name: name, Description: sf.Tag.Get("jsonschema"), Index: sf.Index},
		}
		f.defaultValue, f.hasDefault = sf.Tag.Lookup("default")
		f.Required = !f.hasDefault && !slices.Contains(options, "omitempty") && !slices.Contains(options, "omitzero")
		if f.hasDefault {
			if err := decodeValue(reflect.New(sf.Type).Elem(), f.defaultValue); err != nil {
				return nil, fmt.Errorf("field %s.%s: default %q: %w", t.Name(), sf.Name, f.defaultValue, err)
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// jsonName returns the name and options of f's json tag, and false for a
// field that jsonschema-go leaves out. jsonschema-go skips embedded fields
// themselves and lists the fields they promote, which reflect.VisibleFields
// also returns.
func jsonName(f reflect.StructField) (name string, options []string, ok bool) {
	if !f.IsExported() || f.Anonymous {
		return "", nil, false
	}
	tag, hasTag := f.Tag.Lookup("json")
	name, rest, hasOptions := strings.Cut(tag, ",")
	options = strings.Split(rest, ",")
	switch {
	case !hasTag || name == "":
		return f.Name, options, true
	case name == "-" && !hasOptions:
		return "", nil, false
	}
	return name, options, true
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

// decodeValue sets dst from s, allocating through pointers first.
func decodeValue(dst reflect.Value, s string) error {
	for dst.Kind() == reflect.Pointer {
		dst.Set(reflect.New(dst.Type().Elem()))
		dst = dst.Elem()
	}
	switch {
	case reflect.PointerTo(dst.Type()).Implements(textUnmarshaler):
		u, _ := dst.Addr().Interface().(encoding.TextUnmarshaler)
		return u.UnmarshalText([]byte(s))
	case dst.Kind() == reflect.String:
		dst.SetString(s)
		return nil
	}
	return json.Unmarshal([]byte(s), dst.Addr().Interface())
}
