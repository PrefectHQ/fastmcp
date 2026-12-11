package fastmcp

import (
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestObjectOutputRefGuards(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		schema *jsonschema.Schema
	}{
		{"missing definition", &jsonschema.Schema{Ref: "#/$defs/Missing"}},
		{"unsupported pointer", &jsonschema.Schema{Ref: "#/allOf/0"}},
		{"cyclic alias", &jsonschema.Schema{Ref: "#/$defs/A", Defs: map[string]*jsonschema.Schema{
			"A": {Ref: "#/$defs/A"},
		}}},
		{"nonobject pointer target", &jsonschema.Schema{Ref: "#/$defs/A/type", Defs: map[string]*jsonschema.Schema{
			"A": {Type: "object"},
		}}},
		{"pointer traverses primitive", &jsonschema.Schema{Ref: "#/$defs/A/type/next", Defs: map[string]*jsonschema.Schema{
			"A": {Type: "object"},
		}}},
		{"schema cannot be encoded", &jsonschema.Schema{Extra: map[string]any{"invalid": make(chan int)}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if isObjectOutput(tc.schema) {
				t.Fatal("unresolved reference describes an object")
			}
		})
	}
}

func TestObjectOutputNestedLocalReference(t *testing.T) {
	t.Parallel()
	s := &jsonschema.Schema{
		Ref: "#/$defs/Container/properties/Value",
		Defs: map[string]*jsonschema.Schema{
			"Container": {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"Value": {Type: "object"},
				},
			},
		},
	}
	if !isObjectOutput(s) {
		t.Fatal("nested local reference describes an object")
	}
}
