package fastmcp_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type searchArgs struct {
	Query string `json:"query" jsonschema:"Words to search for"`
	Sort  string `json:"sort,omitempty" enum:"newest,oldest" default:"newest"`
}

func search(_ context.Context, in searchArgs) (string, error) { return in.Query + " " + in.Sort, nil }

func TestToolListsItsOptions(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "search", search,
		fastmcp.Description("Search notes."),
		fastmcp.Title("Search"),
		fastmcp.ReadOnly(),
		fastmcp.Tags("notes"),
		fastmcp.Meta(map[string]any{"owner": "docs"}),
		fastmcp.UI("ui://notes/chart"))
	cs := connect(t, s)

	tool := listedTool(t, cs, "search")

	want := `{"_meta":{"fastmcp":{"tags":["notes"]},"owner":"docs","ui":{"resourceUri":"ui://notes/chart"}},` +
		`"annotations":{"idempotentHint":false,"readOnlyHint":true},"description":"Search notes.",` +
		`"inputSchema":{"additionalProperties":false,"properties":{` +
		`"query":{"description":"Words to search for","type":"string"},` +
		`"sort":{"default":"newest","enum":["newest","oldest"],"type":"string"}},` +
		`"required":["query"],"type":"object"},"name":"search",` +
		`"outputSchema":{"properties":{"result":{"type":"string"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true},"title":"Search"}`
	if got := wireJSON(t, tool); got != want {
		t.Fatalf("got %s", got)
	}
}

func TestToolSchemaOptionsReplaceTheDerivedSchemas(t *testing.T) {
	t.Parallel()
	input := &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"query": {Type: "string", MinLength: jsonschema.Ptr(1)}},
	}
	output := &jsonschema.Schema{Type: "string", Description: "Matching notes"}
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "search", search, fastmcp.InputSchema(input), fastmcp.OutputSchema(output))
	cs := connect(t, s)

	tool := listedTool(t, cs, "search")

	got := wireJSON(t, map[string]any{"in": tool.InputSchema, "out": tool.OutputSchema})
	want := `{"in":{"properties":{"query":{"minLength":1,"type":"string"}},"type":"object"},` +
		`"out":{"properties":{"result":{"description":"Matching notes","type":"string"}},` +
		`"required":["result"],"type":"object","x-fastmcp-wrap-result":true}}`
	if got != want {
		t.Fatalf("got %s", got)
	}
}

func TestInputSchemaOptionValidatesArguments(t *testing.T) {
	t.Parallel()
	input := &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"query": {Type: "string", MinLength: jsonschema.Ptr(1)}},
	}
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "search", search, fastmcp.InputSchema(input))
	cs := connect(t, s)

	res := callTool(t, cs, "search", map[string]any{"query": ""})

	want := `invalid arguments: "query" must be at least 1 characters long`
	if got := errorText(t, res); got != want {
		t.Fatalf("got %q", got)
	}
}

// panicOf returns the value register panics with, or nil.
func panicOf(register func()) (recovered any) {
	defer func() { recovered = recover() }()
	register()
	return nil
}

type unsupportedArgs struct {
	C chan int `json:"c"`
}

func TestRegistrationPanicsOnABadSchema(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	unresolvable := &jsonschema.Schema{Type: "object", Ref: "#/nowhere"}

	tests := []struct {
		name     string
		register func()
		want     string
	}{
		{
			"argument type has no schema",
			func() {
				fastmcp.AddTool(s, "t", func(context.Context, unsupportedArgs) (string, error) { return "", nil })
			},
			`fastmcp: tool "t": input schema: For[fastmcp_test.unsupportedArgs](): type chan int is unsupported by jsonschema`,
		},
		{
			"argument type is not an object",
			func() {
				fastmcp.AddTool(s, "t", func(context.Context, *searchArgs) (string, error) { return "", nil })
			},
			`fastmcp: tool "t": the input schema's type must be "object"`,
		},
		{
			"input schema option is not an object",
			func() {
				fastmcp.AddTool(s, "t", search, fastmcp.InputSchema(&jsonschema.Schema{Type: "string"}))
			},
			`fastmcp: tool "t": the input schema's type must be "object"`,
		},
		{
			"input schema option does not resolve",
			func() { fastmcp.AddTool(s, "t", search, fastmcp.InputSchema(unresolvable)) },
			`fastmcp: tool "t": input schema: JSON Pointer "/nowhere": no schema field "nowhere"`,
		},
		{
			"result type has no schema",
			func() {
				fastmcp.AddTool(s, "t", func(context.Context, struct{}) (chan int, error) { return nil, nil })
			},
			`fastmcp: tool "t": output schema: For[chan int](): type chan int is unsupported by jsonschema`,
		},
		{
			"output schema option does not resolve",
			func() { fastmcp.AddTool(s, "t", search, fastmcp.OutputSchema(unresolvable)) },
			`fastmcp: tool "t": output schema: JSON Pointer "/nowhere": no schema field "nowhere"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := fmt.Sprint(panicOf(tt.register)); got != tt.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestToolsCanBeAddedWhileServing(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	cs := connect(t, s)

	fastmcp.AddTool(s, "greet", greet)

	if tool := listedTool(t, cs, "greet"); tool.InputSchema == nil {
		t.Fatal("no input schema")
	}
}
