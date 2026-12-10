package schema_test

import (
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

type described struct {
	Query string `json:"query" jsonschema:"Words to search for"`
	Limit int    `json:"limit" jsonschema:"Maximum results"`
}

type optional struct {
	Query  string `json:"query"`
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitzero"`
	Plain  string
	Count  int    `json:",omitempty"`
	Ignore string `json:"-"`
	hidden string //nolint:unused // present to show that unexported fields are skipped
}

type defaults struct {
	Limit   int      `json:"limit,omitempty" default:"10"`
	Sort    string   `json:"sort" default:"newest"`
	Ratio   float64  `json:"ratio" default:"0.5"`
	Labels  []string `json:"labels" default:"[\"inbox\"]"`
	Pattern string   `json:"pattern"`
}

type enums struct {
	Sort  string `json:"sort" enum:"newest,oldest"`
	Level int    `json:"level" enum:"1,2,3"`
	Order string `json:"order,omitempty" enum:"asc,desc" default:"asc"`
}

type filter struct {
	Status string `json:"status" enum:"open,closed" default:"open"`
	Owner  string `json:"owner" jsonschema:"Who owns the item"`
}

type page struct {
	Size   int    `json:"size,omitempty" default:"20"`
	Cursor string `json:"cursor,omitempty"`
}

type item struct {
	Kind string `json:"kind" enum:"note,task"`
}

type label struct {
	Color string `json:"color" enum:"red,blue"`
}

type nested struct {
	Name   string           `json:"name"`
	Filter filter           `json:"filter"`
	Page   *page            `json:"page,omitempty"`
	Items  []item           `json:"items"`
	Pairs  [2]item          `json:"pairs"`
	Labels map[string]label `json:"labels,omitempty"`
}

func TestForMatchesGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func() (*schema.Schema, error)
	}{
		{"described", schema.For[described]},
		{"optional", schema.For[optional]},
		{"defaults", schema.For[defaults]},
		{"enums", schema.For[enums]},
		{"nested", schema.For[nested]},
		{"headers", schema.For[headers]},
		{"headers_in_group", schema.For[headersInGroup]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := tc.build()
			if err != nil {
				t.Fatal(err)
			}
			assertGolden(t, tc.name, s.JSON())
		})
	}
}

func assertGolden(t *testing.T, name string, s *jsonschema.Schema) {
	t.Helper()
	got, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", name+".json")
	if *update {
		if werr := os.WriteFile(path, got, 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
	want, err := fs.ReadFile(os.DirFS("testdata"), name+".json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("schema for %s differs from %s\ngot:\n%s\nwant:\n%s", name, path, got, want)
	}
}

type headers struct {
	Region string `json:"region" mcpheader:"Region"`
	Count  int    `json:"count,omitempty" mcpheader:"Count"`
	Dry    bool   `json:"dry,omitempty" mcpheader:"Dry-Run"`
	Query  string `json:"query"`
}

type headersInGroup struct {
	Limits struct {
		Zone string `json:"zone" mcpheader:"Zone"`
	} `json:"limits"`
	Tenant string `json:"tenant" mcpheader:"Tenant"`
}

type headerOnNumber struct {
	Ratio float64 `json:"ratio" mcpheader:"Ratio"`
}

type headerOnObject struct {
	Page page `json:"page" mcpheader:"Page"`
}

type headerOnPointer struct {
	Region *string `json:"region" mcpheader:"Region"`
}

type headerOnAny struct {
	Value any `json:"value" mcpheader:"Value"`
}

type headerEmpty struct {
	Region string `json:"region" mcpheader:""`
}

type headerNotAToken struct {
	Region string `json:"region" mcpheader:"Reg ion"`
}

type headerNonASCII struct {
	Region string `json:"region" mcpheader:"Región"`
}

type headerDuplicate struct {
	A string `json:"a" mcpheader:"Region"`
	B string `json:"b" mcpheader:"region"`
}

type headerInSlice struct {
	Items []headerItem `json:"items"`
}

type headerInMap struct {
	Items map[string]headerItem `json:"items"`
}

type headerItem struct {
	Zone string `json:"zone" mcpheader:"Zone"`
}

type unsupported struct {
	C chan int `json:"c"`
}

type badDefault struct {
	Limit int `json:"limit" default:"ten"`
}

type wrongTypeDefault struct {
	Limit int `json:"limit" default:"\"ten\""`
}

type defaultOutsideEnum struct {
	Sort string `json:"sort" enum:"newest,oldest" default:"random"`
}

type badEnum struct {
	Level int `json:"level" enum:"1,two"`
}

type defaultInSlice struct {
	Items []page `json:"items"`
}

type defaultInMap struct {
	Pages map[string]page `json:"pages"`
}

func TestForRejectsBadTags(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func() (*schema.Schema, error)
		want  string
	}{
		{
			"unsupported type",
			schema.For[unsupported],
			"For[schema_test.unsupported](): type chan int is unsupported by jsonschema",
		},
		{
			"default that is not JSON",
			schema.For[badDefault],
			`field badDefault.Limit: default "ten": invalid character 'e' in literal true (expecting 'r')`,
		},
		{
			"default of the wrong type",
			schema.For[wrongTypeDefault],
			`validating /properties/limit: type: ten has type "string", want "integer"`,
		},
		{
			"default outside the enum",
			schema.For[defaultOutsideEnum],
			`validating /properties/sort: enum: random does not equal any of: [newest oldest]`,
		},
		{
			"enum value that is not JSON",
			schema.For[badEnum],
			`field badEnum.Level: enum value "two": invalid character 'w' in literal true (expecting 'r')`,
		},
		{
			"default inside a slice element",
			schema.For[defaultInSlice],
			"field page.Size: a default inside an array item or map value is not applied, so it is not allowed",
		},
		{
			"default inside a map value",
			schema.For[defaultInMap],
			"field page.Size: a default inside an array item or map value is not applied, so it is not allowed",
		},
		{
			"header on a number",
			schema.For[headerOnNumber],
			`field headerOnNumber.Ratio: mcpheader needs a string, integer, or boolean property, not number`,
		},
		{
			"header on a property with no type",
			schema.For[headerOnAny],
			`field headerOnAny.Value: mcpheader needs a string, integer, or boolean property, and this property has no single type`,
		},
		{
			"header on an object",
			schema.For[headerOnObject],
			`field headerOnObject.Page: mcpheader needs a string, integer, or boolean property, not object`,
		},
		{
			"header on a pointer",
			schema.For[headerOnPointer],
			`field headerOnPointer.Region: mcpheader needs a string, integer, or boolean property, not ["null","string"]`,
		},
		{
			"empty header name",
			schema.For[headerEmpty],
			`field headerEmpty.Region: mcpheader name "" is not an HTTP field-name token`,
		},
		{
			"header name with a space",
			schema.For[headerNotAToken],
			`field headerNotAToken.Region: mcpheader name "Reg ion" is not an HTTP field-name token`,
		},
		{
			"header name that is not ASCII",
			schema.For[headerNonASCII],
			`field headerNonASCII.Region: mcpheader name "Región" is not an HTTP field-name token`,
		},
		{
			"duplicate header names",
			schema.For[headerDuplicate],
			`field headerDuplicate.B: mcpheader name "region" repeats "Region" from another property, and names are compared without case`,
		},
		{
			"header inside a slice element",
			schema.For[headerInSlice],
			"field headerItem.Zone: mcpheader is not allowed inside an array item or map value",
		},
		{
			"header inside a map value",
			schema.For[headerInMap],
			"field headerItem.Zone: mcpheader is not allowed inside an array item or map value",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.build()
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFromKeepsTheSchema(t *testing.T) {
	t.Parallel()
	in := &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"a": {Type: "integer"}},
	}

	s, err := schema.From(in)
	if err != nil {
		t.Fatal(err)
	}
	in.Properties["a"].Type = "string"

	assertGolden(t, "from", s.JSON())
}

func TestFromRejectsInvalidSchemas(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   *jsonschema.Schema
		want string
	}{
		{"nil", nil, "schema is nil"},
		{
			"unresolvable reference",
			&jsonschema.Schema{Ref: "#/$defs/missing"},
			`JSON Pointer "/$defs/missing": no key "missing" in map`,
		},
		{
			"default of the wrong type",
			&jsonschema.Schema{Type: "integer", Default: json.RawMessage(`"x"`)},
			`validating root: type: x has type "string", want "integer"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := schema.From(tc.in)
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestJSONReturnsACopy(t *testing.T) {
	t.Parallel()
	s := mustFor[described](t)

	s.JSON().Properties["query"].Description = "changed"

	if got := s.JSON().Properties["query"].Description; got != "Words to search for" {
		t.Errorf("description is %q after changing a copy", got)
	}
}

func mustFor[T any](t *testing.T) *schema.Schema {
	t.Helper()
	s, err := schema.For[T]()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type primitives struct {
	S string  `json:"s"`
	I int     `json:"i"`
	F float64 `json:"f"`
	B bool    `json:"b"`
}

type withSlice struct {
	S []string `json:"s"`
}

type withPointer struct {
	S *string `json:"s"`
}

type withStruct struct {
	P primitives `json:"p"`
}

func TestShape(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		schema           func(*testing.T) *schema.Schema
		isObject, isFlat bool
	}{
		{"struct of primitives", mustFor[primitives], true, true},
		{"empty struct", mustFor[struct{}], true, false},
		{"struct with a slice", mustFor[withSlice], true, false},
		{"struct with a pointer", mustFor[withPointer], true, false},
		{"struct with a struct", mustFor[withStruct], true, false},
		{"map", mustFor[map[string]string], true, false},
		{"string", mustFor[string], false, false},
		{"pointer to struct", mustFor[*primitives], false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := tc.schema(t)
			if got := s.IsObject(); got != tc.isObject {
				t.Errorf("IsObject() = %v, want %v", got, tc.isObject)
			}
			if got := s.IsFlat(); got != tc.isFlat {
				t.Errorf("IsFlat() = %v, want %v", got, tc.isFlat)
			}
		})
	}
}
