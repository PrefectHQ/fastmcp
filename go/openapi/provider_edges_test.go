package openapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestGeneratedNamesSkipOccupiedSuffixes(t *testing.T) {
	t.Parallel()
	operations := `{
		"/a":{"get":{"operationId":"fetch","responses":{}}},
		"/b":{"get":{"operationId":"fetch_2","responses":{}}},
		"/c":{"get":{"operationId":"fetch__alias","responses":{}}},
		"/d":{"get":{"summary":"!!!","responses":{}}}
	}`
	spec := `{"openapi":"3.1.0","info":{"title":"Pets","version":"1"},"paths":` + operations + "}"
	p, err := openapi.NewProvider([]byte(spec), openapi.WithBaseURL("http://pets.test"))
	if err != nil {
		t.Fatal(err)
	}
	tools, err := p.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if want := []string{"fetch", "fetch_2", "fetch_3", "GET_d"}; !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
}

func TestLongLocalRefChain(t *testing.T) {
	t.Parallel()
	schemas := map[string]any{"S70": map[string]any{"type": "string"}}
	for i := range 70 {
		schemas[fmt.Sprintf("S%d", i)] = map[string]any{"$ref": fmt.Sprintf("#/components/schemas/S%d", i+1)}
	}
	raw, err := json.Marshal(schemas)
	if err != nil {
		t.Fatal(err)
	}
	doc := `{"openapi":"3.1.0","info":{"title":"refs","version":"1"},"paths":{},"components":{"schemas":` + string(raw) + "}}"
	_, err = openapi.NewProvider([]byte(doc), openapi.WithBaseURL("http://pets.test"))
	if err == nil || !strings.Contains(err.Error(), "chain") {
		t.Fatalf("error = %v", err)
	}
}

func TestTemplateWithoutVariables(t *testing.T) {
	t.Parallel()
	doc := strings.ReplaceAll(petsDoc, "/pets/{id}", "/pets")
	doc = strings.ReplaceAll(doc, `"in": "path"`, `"in": "query"`)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) { return jsonResponse(r, 200, `{"name":"Rex"}`), nil })
	p, err := openapi.NewProvider([]byte(doc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: rt}), openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	if err != nil {
		t.Fatal(err)
	}
	got, served, err := p.ReadResource(t.Context(), &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "resource://get_pet"}})
	if err != nil || !served || got.Contents[0].Text != `{"name": "Rex"}` {
		t.Fatalf("contents = %v, served %v, error %v", got, served, err)
	}
}

func TestInvalidRouteURL(t *testing.T) {
	t.Parallel()
	doc := strings.ReplaceAll(petsDoc, "/pets/{id}", "/pets%zz/{id}")
	p, err := openapi.NewProvider([]byte(doc), openapi.WithServerURL())
	if err != nil {
		t.Fatal(err)
	}
	result, served, err := p.CallTool(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_pet", Arguments: json.RawMessage(`{"id":"7"}`)}})
	if err != nil || !served {
		t.Fatalf("served = %v, error = %v", served, err)
	}
	call, ok := result.(*mcp.CallToolResult)
	if !ok || !call.IsError {
		t.Fatalf("result = %v", result)
	}
	content, ok := call.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(content.Text, "invalid URL escape") {
		t.Fatalf("content = %v", call.Content)
	}
}

func TestNonObjectResponseForAnObjectTool(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) { return jsonResponse(r, 200, "42"), nil })
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	result, served, err := p.CallTool(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_pet", Arguments: json.RawMessage(`{"id":"7"}`)}})
	if err != nil || !served {
		t.Fatalf("served = %v, error = %v", served, err)
	}
	call, ok := result.(*mcp.CallToolResult)
	if !ok || call.IsError {
		t.Fatalf("result = %v", result)
	}
	raw, err := json.Marshal(call.StructuredContent)
	if err != nil || string(raw) != `{"result":42}` {
		t.Errorf("structured content = %s, error = %v", raw, err)
	}
}

func TestProviderRefusesUnresolvedReferences(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"external-ref", "missing-ref"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			doc := readFile(t, "testdata/refused/"+file+".json")
			_, err := openapi.NewProvider(doc, openapi.WithBaseURL("https://pets.test"))
			if err == nil {
				t.Fatal("accepted unresolved reference")
			}
		})
	}
}

func TestReferencedBodySendsInheritedAndLocalFields(t *testing.T) {
	t.Parallel()
	doc := readFile(t, "testdata/docs/request-body-ref-siblings.json")
	c := callCase{Tool: "make_thing", Arguments: json.RawMessage(`{"name":"Milo","middle":7,"local":"here"}`)}
	c.Response.Status = http.StatusOK
	c.Response.Type = "application/json"
	c.Response.Body = `{"ok":true}`
	sent, result := c.run(t, doc)
	if len(sent) != 1 {
		t.Fatalf("sent %d requests, result = %v", len(sent), result)
	}
	if got := sent[0].Body; got != string(c.Arguments) {
		t.Errorf("sent body %s, want %s", got, c.Arguments)
	}
}
