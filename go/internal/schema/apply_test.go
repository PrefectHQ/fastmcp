package schema_test

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/PrefectHQ/fastmcp/go/internal/schema"
)

type applyPage struct {
	Size   int    `json:"size,omitempty" default:"20"`
	Cursor string `json:"cursor,omitempty"`
}

type applyArgs struct {
	Query string    `json:"query,omitempty"`
	Limit int       `json:"limit" default:"10"`
	ID    int64     `json:"id,omitempty"`
	Big   uint64    `json:"big,omitempty"`
	Ratio float64   `json:"ratio,omitempty"`
	IDs   []int64   `json:"ids,omitempty"`
	Page  applyPage `json:"page,omitempty"`
}

func TestApplyFillsDefaults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
	}{
		{"missing arguments", ``, `{"limit":10,"page":{"size":20}}`},
		{"null arguments", `null`, `{"limit":10,"page":{"size":20}}`},
		{"empty object", `{}`, `{"limit":10,"page":{"size":20}}`},
		{"given values win", `{"limit":3,"page":{"size":5}}`, `{"limit":3,"page":{"size":5}}`},
		{"nested default", `{"page":{"cursor":"c"}}`, `{"limit":10,"page":{"cursor":"c","size":20}}`},
		{"large integer", `{"id":9007199254740993}`, `{"id":9007199254740993,"limit":10,"page":{"size":20}}`},
		{"largest uint64", `{"big":18446744073709551615}`, `{"big":18446744073709551615,"limit":10,"page":{"size":20}}`},
		{"integer written as a float", `{"limit":3.0,"ids":[1e2]}`, `{"ids":[100],"limit":3,"page":{"size":20}}`},
		{"float", `{"ratio":1.5}`, `{"limit":10,"page":{"size":20},"ratio":1.5}`},
	}
	s := mustFor[applyArgs](t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := s.Apply(json.RawMessage(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

type applyRequired struct {
	Item  string `json:"item"`
	Count *int   `json:"count,omitempty"`
}

func TestApplyRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
	}{
		{"wrong type", `{"limit":"x"}`, `"limit" must be an integer, not a string`},
		{"unknown property", `{"extra":1}`, `"extra" is not in the schema`},
		{"unknown properties", `{"b":1,"a":2}`, `"a", "b" are not in the schema`},
		{"wrong type in a nested object", `{"page":{"size":"x"}}`, `"page.size" must be an integer, not a string`},
		{"unknown property in a nested object", `{"page":{"x":1}}`, `"page.x" is not in the schema`},
		{"wrong type in an array", `{"ids":["x"]}`, `"ids[]" must be an integer, not a string`},
		{"not JSON", `{`, `unexpected EOF`},
		{"trailing data", `{} {}`, `arguments hold more than one JSON value`},
		{"number out of range", `{"ratio":1e400}`, `strconv.ParseFloat: parsing "1e400": value out of range`},
		{"number out of range in an array", `{"ids":[1e400]}`, `strconv.ParseFloat: parsing "1e400": value out of range`},
	}
	s := mustFor[applyArgs](t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Apply(json.RawMessage(tc.in))
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestApplyNamesMissingAndNullableArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
	}{
		{"missing required", `{}`, `"item" is required`},
		{"wrong type for a nullable", `{"item":"eggs","count":"x"}`, `"count" must be null or an integer, not a string`},
	}
	s := mustFor[applyRequired](t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Apply(json.RawMessage(tc.in))
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestApplyDescribesConstraints(t *testing.T) {
	t.Parallel()
	page := &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"size": {Type: "integer", Maximum: jsonschema.Ptr(50.0)}},
	}
	s, err := schema.From(&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"count":  {Type: "integer", Minimum: jsonschema.Ptr(1.0)},
			"limit":  {Type: "integer", Maximum: jsonschema.Ptr(100.0)},
			"above":  {Type: "number", ExclusiveMinimum: jsonschema.Ptr(0.5)},
			"below":  {Type: "number", ExclusiveMaximum: jsonschema.Ptr(2.5)},
			"query":  {Type: "string", MinLength: jsonschema.Ptr(1)},
			"code":   {Type: "string", MaxLength: jsonschema.Ptr(3)},
			"tag":    {Type: "string", Pattern: "^[a-z]+$"},
			"sort":   {Type: "string", Enum: []any{"newest", "oldest"}},
			"tags":   {Type: "array", MaxItems: jsonschema.Ptr(1)},
			"one":    {Type: "array", Items: &jsonschema.Schema{Type: "integer"}},
			"page":   {Ref: "#/$defs/page"},
			"a/b~c":  {Type: "integer"},
			"either": {AnyOf: []*jsonschema.Schema{{Type: "integer"}, {Type: "boolean"}}},
		},
		Defs: map[string]*jsonschema.Schema{"page": page},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, in, want string
	}{
		{"minimum", `{"count":0}`, `"count" must be at least 1`},
		{"maximum", `{"limit":101}`, `"limit" must be at most 100`},
		{"exclusive minimum", `{"above":0.5}`, `"above" must be greater than 0.5`},
		{"exclusive maximum", `{"below":2.5}`, `"below" must be less than 2.5`},
		{"min length", `{"query":""}`, `"query" must be at least 1 characters long`},
		{"max length", `{"code":"abcd"}`, `"code" must be at most 3 characters long`},
		{"pattern", `{"tag":"URGENT"}`, `"tag" must match the regular expression "^[a-z]+$"`},
		{"enum", `{"sort":"random"}`, `"sort" must be one of [newest oldest]`},
		{"through a reference", `{"page":{"size":51}}`, `"page.size" must be at most 50`},
		{"escaped name", `{"a/b~c":"x"}`, `"a/b~c" must be an integer, not a string`},
		{"other keyword", `{"tags":[1,2]}`, `"tags": maxItems: array length 2 is greater than 1`},
		{
			"keyword with nested errors", `{"either":"x"}`,
			`"either": anyOf: did not validate against any of [<anonymous schema> <anonymous schema>]:` + "\n" +
				`validating /properties/either/anyOf/0: type: x has type "string", want "integer"` + "\n" +
				`validating /properties/either/anyOf/1: type: x has type "string", want "boolean"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Apply(json.RawMessage(tc.in))
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestApplyDescribesAMismatchAtTheRoot(t *testing.T) {
	t.Parallel()
	s, err := schema.From(&jsonschema.Schema{Type: "object", MaxProperties: jsonschema.Ptr(1)})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, in, want string
	}{
		{"wrong type", `[1]`, `the arguments must be an object, not an array`},
		{"other keyword", `{"a":1,"b":2}`, `maxProperties: object has 2 properties, greater than 1`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Apply(json.RawMessage(tc.in))
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

type inputLists struct {
	Tags   []string              `json:"tags,omitempty"`
	Groups map[string][]int      `json:"groups,omitempty"`
	Grid   [][]int               `json:"grid,omitempty"`
	Pages  []struct{ IDs []int } `json:"pages,omitempty"`
	Maybe  *[]string             `json:"maybe,omitempty"`
}

func TestAListInAnInputIsNeverNull(t *testing.T) {
	t.Parallel()
	s, err := schema.ForInput[inputLists]()
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{
		`{"tags":null}`:            `"tags" must be an array, not null`,
		`{"groups":{"a":null}}`:    `"groups" must be an array, not null`,
		`{"grid":[null]}`:          `"grid[]" must be an array, not null`,
		`{"pages":[{"IDs":null}]}`: `"pages[].IDs" must be an array, not null`,
	}
	for in, want := range refused {
		if _, err := s.Apply(json.RawMessage(in)); err == nil || err.Error() != want {
			t.Errorf("%s: got error %v, want %q", in, err, want)
		}
	}
	if _, err := s.Apply(json.RawMessage(`{"maybe":null}`)); err != nil {
		t.Errorf("a pointer to a list: %v", err)
	}
	if got := s.JSON().Properties["tags"].Type; got != "array" {
		t.Errorf("tags has the type %q", got)
	}
}

func TestForInputRejectsWhatForDoes(t *testing.T) {
	t.Parallel()
	if _, err := schema.ForInput[func()](); err == nil {
		t.Fatal("a function has a schema")
	}
}
