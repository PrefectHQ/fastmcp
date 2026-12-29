package schema

import (
	"reflect"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// described maps a type to the description each top-level property of
// that type gets, which [DescribeType] registers.
var described sync.Map // reflect.Type -> string

// DescribeType gives every top-level property of type t, in the schemas
// [For] builds from then on, the description text: alone when the field's
// jsonschema tag gives none, or after the tag's description and a blank
// line when that does not already hold text. Python FastMCP describes a
// SessionId parameter this way, so a model learns from the schema what to
// pass. jsonschema-go has no hook for a type's description, so the
// package that declares the type registers it here.
func DescribeType(t reflect.Type, text string) { described.Store(t, text) }

// applyDescriptions adds the registered descriptions to the top-level
// properties of s, the schema of t.
func applyDescriptions(t reflect.Type, s *jsonschema.Schema) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for _, f := range reflect.VisibleFields(t) {
		stored, ok := described.Load(f.Type)
		name, named := jsonName(f)
		if !ok || !named {
			continue
		}
		text, _ := stored.(string)
		prop := s.Properties[name]
		switch {
		case prop.Description == "":
			prop.Description = text
		case !strings.Contains(prop.Description, text):
			prop.Description += "\n\n" + text
		}
	}
}
