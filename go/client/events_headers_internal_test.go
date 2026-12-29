package client

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestInvalidHeaderAnnotationsAreFoundAsPythonFindsThem(t *testing.T) {
	t.Parallel()
	prop := func(fields string) string {
		return `{"type":"object","properties":{"repo":` + fields + `}}`
	}
	cases := []struct{ name, schema, want string }{
		{"valid", prop(`{"type":"string","x-mcp-header":"Repo"}`), ""},
		{"none", `{"type":"object"}`, ""},
		{"on the root", `{"x-mcp-header":"Root"}`, "x-mcp-header found at a schema position not reachable via a pure `properties` chain"},
		{"under items", `{"items":{"x-mcp-header":"Item"}}`, "x-mcp-header found at a schema position not reachable via a pure `properties` chain"},
		{"under anyOf", `{"anyOf":[{"x-mcp-header":"Any"}]}`, "x-mcp-header found at a schema position not reachable via a pure `properties` chain"},
		{"under $defs", `{"$defs":{"d":{"x-mcp-header":"Def"}}}`, "x-mcp-header found at a schema position not reachable via a pure `properties` chain"},
		{"not a string", prop(`{"type":"string","x-mcp-header":7}`), `property "repo": x-mcp-header must be a string`},
		{"not a token", prop(`{"type":"string","x-mcp-header":"two words"}`), `property "repo": x-mcp-header "two words" is not an RFC 9110 token`},
		{"on a number", prop(`{"type":"number","x-mcp-header":"Repo"}`), `property "repo": x-mcp-header is only permitted on integer/string/boolean properties`},
		{"twice", `{"properties":{"a":{"type":"string","x-mcp-header":"Same"},"b":{"type":"string","x-mcp-header":"same"}}}`, "duplicates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var schema map[string]any
			if err := json.Unmarshal([]byte(tc.schema), &schema); err != nil {
				t.Fatal(err)
			}

			got := invalidHeaderAnnotation(schema)

			if tc.name == "twice" {
				if got == "" {
					t.Fatal("a duplicate passed")
				}
				return
			}
			if got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestEventHeadersRenderArgumentsAsPythonDoes(t *testing.T) {
	t.Parallel()
	c := &Client{}
	c.setParamHeaders("e", []paramHeader{
		{[]string{"text"}, "Text"},
		{[]string{"flag"}, "Flag"},
		{[]string{"count"}, "Count"},
		{[]string{"ratio"}, "Ratio"},
		{[]string{"nested", "id"}, "Id"},
		{[]string{"text", "deeper"}, "Deeper"},
		{[]string{"list"}, "List"},
		{[]string{"missing"}, "Missing"},
	})

	header := c.eventHeaders("e", map[string]any{
		"text": "café", "flag": true, "count": 3, "ratio": 1.5,
		"nested": map[string]any{"id": "n1"}, "list": []any{1},
	})

	got := fmt.Sprint(header)
	want := "map[Mcp-Name:[e] Mcp-Param-Count:[3] Mcp-Param-Flag:[true] Mcp-Param-Id:[n1] Mcp-Param-Ratio:[1.5] Mcp-Param-Text:[=?base64?Y2Fmw6k=?=]]"
	if got != want {
		t.Fatalf("got %s", got)
	}
}
