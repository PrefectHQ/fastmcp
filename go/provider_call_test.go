package fastmcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestAMountedToolChecksItsParamHeadersAsALocalOneDoes(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "deploy", func(context.Context, regionArgs) (string, error) { return "deployed", nil })
	main := fastmcp.New("web", withTestStateKey())
	main.Mount(child)
	web := httptest.NewServer(main.Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct {
		header http.Header
		want   string
	}{
		"matching header":  {http.Header{"Mcp-Param-Region": {"us-west1"}}, "deployed"},
		"missing header":   {nil, `"code":-32020`},
		"mismatched value": {http.Header{"Mcp-Param-Region": {"eu-west1"}}, `"code":-32020`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, body := callWithHeaders(t, web.URL, c.header)

			if !strings.Contains(body, c.want) {
				t.Fatalf("body %s, want %s", body, c.want)
			}
		})
	}
}

// schemaProvider serves one tool, "pick", with the given input schema, and
// answers each call with "picked".
type schemaProvider struct {
	fastmcp.BaseProvider
	schema  any
	listErr error
}

func (p schemaProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "pick", InputSchema: p.schema}}, p.listErr
}

func (p schemaProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "pick" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "picked"}}}, true, nil
}

var pickSchema = &jsonschema.Schema{
	Type:       "object",
	Properties: map[string]*jsonschema.Schema{"n": {Type: "integer"}},
	Required:   []string{"n"},
}

func TestAProviderToolsArgumentsAreCheckedAgainstItsSchema(t *testing.T) {
	t.Parallel()
	asMap := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}
	cases := map[string]struct {
		provider schemaProvider
		args     map[string]any
		want     string
	}{
		"valid":                {schemaProvider{schema: pickSchema}, map[string]any{"n": 2}, "picked"},
		"wrong type":           {schemaProvider{schema: pickSchema}, map[string]any{"n": "two"}, "invalid arguments"},
		"schema as a map":      {schemaProvider{schema: asMap}, map[string]any{"n": "two"}, "invalid arguments"},
		"unresolvable schema":  {schemaProvider{schema: map[string]any{"type": "object", "$ref": "https://example.com/s.json"}}, map[string]any{"n": "two"}, "picked"},
		"schema not a schema":  {schemaProvider{schema: map[string]any{"type": 5}}, nil, "picked"},
		"unmarshalable schema": {schemaProvider{schema: map[string]any{"c": make(chan int)}}, nil, "picked"},
		"list fails":           {schemaProvider{schema: pickSchema, listErr: errors.New("down")}, map[string]any{"n": "two"}, "picked"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("checked")
			s.AddProvider(c.provider)

			res := callTool(t, connect(t, s), "pick", c.args)

			text, _ := res.Content[0].(*mcp.TextContent)
			if !strings.Contains(text.Text, c.want) {
				t.Fatalf("got %q, want %q", text.Text, c.want)
			}
		})
	}
}
