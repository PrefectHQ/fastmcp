package middleware_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/middleware"
)

// listWithSchema runs a tools/list through the middleware, with one tool whose
// input schema is the JSON given, and returns the schema it comes out with
// as compact JSON.
func listWithSchema(t *testing.T, schema string) string {
	t.Helper()
	var tree any
	if err := json.Unmarshal([]byte(schema), &tree); err != nil {
		t.Fatal(err)
	}
	res := listTools(t, []*mcp.Tool{{Name: "t", InputSchema: tree}})
	out, err := json.Marshal(res.Tools[0].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// listTools returns what the middleware makes of a list of tools.
func listTools(t *testing.T, tools []*mcp.Tool) *mcp.ListToolsResult {
	t.Helper()
	m := middleware.NewDereferenceRefsMiddleware()
	res, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return &mcp.ListToolsResult{Tools: tools}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// sameJSON returns got and want as compact JSON with sorted keys.
func sameJSON(t *testing.T, got, want string) (string, string) {
	t.Helper()
	norm := func(s string) string {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		out, _ := json.Marshal(v)
		return string(out)
	}
	return norm(got), norm(want)
}

func TestDereferenceRefs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			"inlines a definition and drops $defs",
			`{"$defs":{"Color":{"type":"string","enum":["red","blue"]}},"type":"object","properties":{"color":{"$ref":"#/$defs/Color"}}}`,
			`{"type":"object","properties":{"color":{"type":"string","enum":["red","blue"]}}}`,
		},
		{
			"keywords beside the reference win",
			`{"$defs":{"Color":{"type":"string","description":"a color","default":"red"}},"properties":{"c":{"$ref":"#/$defs/Color","description":"the paint","default":"blue"}}}`,
			`{"properties":{"c":{"type":"string","description":"the paint","default":"blue"}}}`,
		},
		{
			"follows a reference inside a definition",
			`{"$defs":{"A":{"properties":{"b":{"$ref":"#/$defs/B"}}},"B":{"type":"integer"}},"$ref":"#/$defs/A"}`,
			`{"properties":{"b":{"type":"integer"}}}`,
		},
		{
			"inlines in lists",
			`{"$defs":{"S":{"type":"string"}},"anyOf":[{"$ref":"#/$defs/S"},{"type":"null"}]}`,
			`{"anyOf":[{"type":"string"},{"type":"null"}]}`,
		},
		{
			"removes a reference that is not local",
			`{"properties":{"a":{"$ref":"https://example.com/a.json","type":"string"}}}`,
			`{"properties":{"a":{"type":"string"}}}`,
		},
		{
			"leaves a $ref in instance data alone",
			`{"$defs":{"S":{"type":"string"}},"properties":{"a":{"$ref":"#/$defs/S","default":{"$ref":"#/nowhere"},"examples":[{"$ref":"x"}]}}}`,
			`{"properties":{"a":{"type":"string","default":{"$ref":"#/nowhere"},"examples":[{"$ref":"x"}]}}}`,
		},
		{
			"keeps a property named $ref",
			`{"$defs":{"S":{"type":"string"}},"properties":{"$ref":{"$ref":"#/$defs/S"}}}`,
			`{"properties":{"$ref":{"type":"string"}}}`,
		},
		{
			"keeps a map keyword that is not a map of schemas",
			`{"$defs":{"S":{"type":"string"}},"properties":[1],"a":{"$ref":"#/$defs/S"}}`,
			`{"properties":[1],"a":{"type":"string"}}`,
		},
		{
			"reads an escaped pointer",
			`{"$defs":{"a/b":{"type":"string"},"c d":{"type":"integer"}},"properties":{"x":{"$ref":"#/$defs/a~1b"},"y":{"$ref":"#/$defs/c%20d"}}}`,
			`{"properties":{"x":{"type":"string"},"y":{"type":"integer"}}}`,
		},
		{
			"reads a pointer into a list",
			`{"anyOf":[{"type":"string"}],"properties":{"x":{"$ref":"#/anyOf/0"}}}`,
			`{"anyOf":[{"type":"string"}],"properties":{"x":{"type":"string"}}}`,
		},
		{
			"reads a pointer through an alias",
			`{"$defs":{"Alias":{"$ref":"#/$defs/Real"},"Real":{"properties":{"x":{"type":"integer"}}}},"properties":{"p":{"$ref":"#/$defs/Alias/properties/x"}}}`,
			`{"properties":{"p":{"type":"integer"}}}`,
		},
		{
			"resolves a boolean definition",
			`{"$defs":{"Any":true},"properties":{"p":{"$ref":"#/$defs/Any"}}}`,
			`{"properties":{"p":true}}`,
		},
		{
			"keeps nested $defs",
			`{"$defs":{"S":{"type":"string"}},"properties":{"p":{"$defs":{"T":{"type":"null"}},"$ref":"#/$defs/S"}}}`,
			`{"properties":{"p":{"type":"string","$defs":{"T":{"type":"null"}}}}}`,
		},
		{
			"strips a discriminator and requires its tag",
			`{"$defs":{"Cat":{"type":"object","properties":{"kind":{"const":"cat"}}},"Dog":{"type":"object","required":["name"]}},"oneOf":[{"$ref":"#/$defs/Cat"},{"$ref":"#/$defs/Dog"},true],"discriminator":{"propertyName":"kind","mapping":{"cat":"#/$defs/Cat"}}}`,
			`{"oneOf":[{"type":"object","properties":{"kind":{"const":"cat"}},"required":["kind"]},{"type":"object","required":["name","kind"]},true]}`,
		},
		{
			"does not require a tag twice",
			`{"anyOf":[{"required":["kind"]},{"required":"odd"}],"discriminator":{"propertyName":"kind"},"$defs":{}}`,
			`{"anyOf":[{"required":["kind"]},{"required":"odd"}]}`,
		},
		{
			"strips a discriminator without a tag name",
			`{"anyOf":[{"type":"string"}],"discriminator":{"mapping":{}},"$defs":{}}`,
			`{"anyOf":[{"type":"string"}]}`,
		},
		{
			"keeps a property called discriminator and data",
			`{"$defs":{},"properties":{"discriminator":{"type":"string"}},"default":{"discriminator":1},"definitions":3}`,
			`{"properties":{"discriminator":{"type":"string"}},"default":{"discriminator":1},"definitions":3}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, want := sameJSON(t, listWithSchema(t, tt.in), tt.want)
			if got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

// nestedChain returns n definitions that each refer to the one before
// twice, so inlining the last doubles n times.
func nestedChain(n int) string {
	var defs []string
	defs = append(defs, `"D0":{"type":"string"}`)
	for i := 1; i <= n; i++ {
		defs = append(defs, fmt.Sprintf(`"D%d":{"anyOf":[{"$ref":"#/$defs/D%d"},{"$ref":"#/$defs/D%d"}]}`, i, i-1, i-1))
	}
	return fmt.Sprintf(`{"$defs":{%s},"$ref":"#/$defs/D%d"}`, strings.Join(defs, ","), n)
}

func TestDereferenceRefsResolvesOnlyTheRootWhenInliningIsImpossible(t *testing.T) {
	t.Parallel()
	node := `{"type":"object","properties":{"next":{"$ref":"#/$defs/Node"}}}`
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			"a schema that refers to itself",
			`{"title":"Tree","$defs":{"Node":` + node + `},"$ref":"#/$defs/Node"}`,
			`{"title":"Tree","$defs":{"Node":` + node + `},"type":"object","properties":{"next":{"$ref":"#/$defs/Node"}}}`,
		},
		{
			"a chain of aliases at the root",
			`{"$defs":{"A":{"$ref":"#/$defs/B","description":"alias"},"B":{"type":"string","description":"real"},"C":{"$ref":"#/$defs/C"}},"$ref":"#/$defs/A","x":{"$ref":"#/$defs/C"}}`,
			`{"$defs":{"A":{"$ref":"#/$defs/B","description":"alias"},"B":{"type":"string","description":"real"},"C":{"$ref":"#/$defs/C"}},"type":"string","description":"alias","x":{"$ref":"#/$defs/C"}}`,
		},
		{
			"a reference to itself at the root",
			`{"$ref":"#","$defs":{}}`,
			`{"$ref":"#","$defs":{}}`,
		},
		{
			"a root with a type is left as it is",
			`{"type":"object","$defs":{"N":{"$ref":"#/$defs/N"}},"properties":{"n":{"$ref":"#/$defs/N"}}}`,
			`{"type":"object","$defs":{"N":{"$ref":"#/$defs/N"}},"properties":{"n":{"$ref":"#/$defs/N"}}}`,
		},
		{
			"a reference that points nowhere",
			`{"$ref":"#/$defs/Missing","$defs":{}}`,
			`{"$ref":"#/$defs/Missing","$defs":{}}`,
		},
		{
			"a pointer that is not valid",
			`{"$ref":"#/%zz","$defs":{}}`,
			`{"$ref":"#/%zz","$defs":{}}`,
		},
		{
			"a pointer into a number",
			`{"$ref":"#/$defs/n/x","$defs":{"n":3}}`,
			`{"$ref":"#/$defs/n/x","$defs":{"n":3}}`,
		},
		{
			"a list index out of range",
			`{"$ref":"#/a/9","a":[1],"$defs":{}}`,
			`{"$ref":"#/a/9","a":[1],"$defs":{}}`,
		},
		{
			"a list index that is not a number",
			`{"$ref":"#/a/x","a":[1],"$defs":{}}`,
			`{"$ref":"#/a/x","a":[1],"$defs":{}}`,
		},
		{
			"a root reference to a boolean",
			`{"$ref":"#/$defs/T","$defs":{"T":true}}`,
			`{"$ref":"#/$defs/T","$defs":{"T":true}}`,
		},
		{
			"a boolean target with keywords beside the reference",
			`{"$defs":{"T":true},"properties":{"p":{"$ref":"#/$defs/T","description":"d"}},"$ref":"#/$defs/T"}`,
			`{"$defs":{"T":true},"properties":{"p":{"$ref":"#/$defs/T","description":"d"}},"$ref":"#/$defs/T"}`,
		},
		{
			"a pointer through an alias that points nowhere",
			`{"$defs":{"Alias":{"$ref":"#/$defs/Gone"}},"p":{"$ref":"#/$defs/Alias/x"}}`,
			`{"$defs":{"Alias":{"$ref":"#/$defs/Gone"}},"p":{"$ref":"#/$defs/Alias/x"}}`,
		},
		{
			"aliases that refer to each other at the root",
			`{"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"$ref":"#/$defs/A"}},"$ref":"#/$defs/A"}`,
			`{"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"$ref":"#/$defs/A"}},"$ref":"#/$defs/A"}`,
		},
		{
			"more aliases at the root than it follows",
			rootAliases(40),
			rootAliases(40),
		},
		{
			"too many aliases in a pointer",
			aliasChain(40),
			aliasChain(40),
		},
		{
			"an expansion that is too large",
			nestedChain(20),
			resolvedChain(20),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, want := sameJSON(t, listWithSchema(t, tt.in), tt.want)
			if got != want {
				t.Errorf("got  %.300s\nwant %.300s", got, want)
			}
		})
	}
}

// rootAliases returns a schema whose root reference is the first of n
// aliases, with a reference elsewhere that cannot be inlined.
func rootAliases(n int) string {
	var defs []string
	for i := range n {
		defs = append(defs, fmt.Sprintf(`"A%d":{"$ref":"#/$defs/A%d"}`, i, i+1))
	}
	defs = append(defs, fmt.Sprintf(`"A%d":{"type":"string"}`, n), `"Loop":{"$ref":"#/$defs/Loop"}`)
	return fmt.Sprintf(`{"$defs":{%s},"x":{"$ref":"#/$defs/Loop"},"$ref":"#/$defs/A0"}`, strings.Join(defs, ","))
}

// aliasChain returns a schema whose pointer passes through n aliases.
func aliasChain(n int) string {
	var defs []string
	for i := range n {
		defs = append(defs, fmt.Sprintf(`"A%d":{"$ref":"#/$defs/A%d"}`, i, i+1))
	}
	defs = append(defs, fmt.Sprintf(`"A%d":{"properties":{"x":{"type":"string"}}}`, n))
	return fmt.Sprintf(`{"$defs":{%s},"properties":{"p":{"$ref":"#/$defs/A0/properties/x"}},"$ref":"#/$defs/A0/properties/x"}`, strings.Join(defs, ","))
}

// resolvedChain is what nestedChain(n) becomes when it is too large to
// inline: the last definition in place of the root reference.
func resolvedChain(n int) string {
	in := nestedChain(n)
	var tree map[string]any
	_ = json.Unmarshal([]byte(in), &tree)
	delete(tree, "$ref")
	tree["anyOf"] = []any{
		map[string]any{"$ref": fmt.Sprintf("#/$defs/D%d", n-1)},
		map[string]any{"$ref": fmt.Sprintf("#/$defs/D%d", n-1)},
	}
	out, _ := json.Marshal(tree)
	return string(out)
}

func TestDereferenceRefsDoesNotInlineWhatIsTooDeepOrTooLong(t *testing.T) {
	t.Parallel()
	deep := `{"$defs":{"S":{"type":"string"}},"$ref":"#/$defs/S","d":` + strings.Repeat(`{"x":`, 200) + `1` + strings.Repeat(`}`, 200) + `}`
	long := `{"$defs":{"L":{"description":"` + strings.Repeat("x", 3_000_000) + `"}},"properties":{"a":{"$ref":"#/$defs/L"},"b":{"$ref":"#/$defs/L"}},"$ref":"#/$defs/L"}`
	tests := map[string]string{"deep": deep, "long": long}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := listWithSchema(t, in)
			if !strings.Contains(got, `"$defs"`) {
				t.Errorf("the schema was inlined: %.200s", got)
			}
		})
	}
}

func TestDereferenceRefsLeavesTheSchemasItCannotReadAlone(t *testing.T) {
	t.Parallel()
	unencodable := &mcp.Tool{Name: "bad", InputSchema: map[string]any{"a": make(chan int)}}
	boolean := &mcp.Tool{Name: "bool", InputSchema: true}
	missing := &mcp.Tool{Name: "none"}

	res := listTools(t, []*mcp.Tool{unencodable, boolean, missing})

	if res.Tools[0] != unencodable || res.Tools[1] != boolean || res.Tools[2] != missing {
		t.Error("a tool whose schema is not an object was replaced")
	}
}

func TestDereferenceRefsCopiesWhatItChanges(t *testing.T) {
	t.Parallel()
	schema := map[string]any{
		"$defs":      map[string]any{"S": map[string]any{"type": "string"}},
		"properties": map[string]any{"a": map[string]any{"$ref": "#/$defs/S"}},
	}
	output := map[string]any{"$defs": map[string]any{}, "type": "object"}
	changed := &mcp.Tool{Name: "changed", InputSchema: schema, OutputSchema: output}
	plain := &mcp.Tool{Name: "plain", InputSchema: map[string]any{"type": "object"}}
	shared := []*mcp.Tool{plain, changed}

	res := listTools(t, shared)

	if res.Tools[0] != plain || res.Tools[1] == changed {
		t.Error("the unchanged tool was copied or the changed one was not")
	}
	got, _ := json.Marshal(res.Tools[1].InputSchema)
	if string(got) != `{"properties":{"a":{"type":"string"}}}` {
		t.Errorf("input schema = %s", got)
	}
	gotOut, _ := json.Marshal(res.Tools[1].OutputSchema)
	if string(gotOut) != `{"type":"object"}` {
		t.Errorf("output schema = %s", gotOut)
	}
	if shared[1] != changed || changed.InputSchema == nil || schema["$defs"] == nil || output["$defs"] == nil {
		t.Error("the shared tool or its schema was changed")
	}
}

func TestDereferenceRefsReturnsTheSameListWhenNothingChanges(t *testing.T) {
	t.Parallel()
	m := middleware.NewDereferenceRefsMiddleware()
	list := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "a", InputSchema: map[string]any{"type": "object"}}}}

	res, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return list, nil
	})

	if err != nil || res != list {
		t.Errorf("got %p, %v, want the list the server returned", res, err)
	}
}

func TestDereferenceRefsPassesAListErrorOn(t *testing.T) {
	t.Parallel()
	m := middleware.NewDereferenceRefsMiddleware()

	_, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return nil, errSecret
	})

	if err == nil {
		t.Error("the error was swallowed")
	}
}

func TestDereferenceRefsRemembersEachSchema(t *testing.T) {
	t.Parallel()
	m := middleware.NewDereferenceRefsMiddleware()
	list := func(name string) *mcp.ListToolsResult {
		schema := map[string]any{"$defs": map[string]any{"S": map[string]any{"type": "string"}}, "$ref": "#/$defs/S"}
		res, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
			return &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: name, InputSchema: schema}}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	first, second := list("a"), list("b")

	if fmt.Sprintf("%p", first.Tools[0].InputSchema) != fmt.Sprintf("%p", second.Tools[0].InputSchema) {
		t.Error("the same schema was inlined twice")
	}
}

func TestDereferenceRefsKeepsWorkingWhenItsMemoryIsFull(t *testing.T) {
	t.Parallel()
	var tools []*mcp.Tool
	for i := range 1100 {
		schema := map[string]any{"$defs": map[string]any{"S": map[string]any{"const": i}}, "$ref": "#/$defs/S"}
		tools = append(tools, &mcp.Tool{Name: strconv.Itoa(i), InputSchema: schema})
	}

	res := listTools(t, tools)

	got, _ := json.Marshal(res.Tools[1099].InputSchema)
	if string(got) != `{"const":1099}` {
		t.Errorf("schema = %s", got)
	}
}
