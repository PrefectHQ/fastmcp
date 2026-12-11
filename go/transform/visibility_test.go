package transform_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

type regionArgs struct {
	Region string `json:"region" mcpheader:"Region"`
}

// deployServer serves deploy, which binds its region argument to the
// Mcp-Param-Region header, renamed by a transform to ship, whose region
// argument is renamed to where.
func deployServer() *fastmcp.Server {
	s := fastmcp.New("web")
	fastmcp.AddTool(s, "deploy", func(_ context.Context, a regionArgs) (string, error) { return "to " + a.Region, nil })
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"deploy": {Name: "ship", Arguments: map[string]transform.Arg{"region": {Name: "where"}}},
	}))
	return s
}

func TestVisibilityRulesSeeTransformedNames(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		match fastmcp.Match
		want  []string
	}{
		"disabling the new name hides the tool":  {fastmcp.Match{Names: []string{"ship"}}, []string{"keep"}},
		"disabling the old name leaves it alone": {fastmcp.Match{Names: []string{"deploy"}}, []string{"keep", "ship"}},
		"disabling the new key hides the tool":   {fastmcp.Match{Keys: []string{fastmcp.ComponentKey("tool", "ship", "")}}, []string{"keep"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := deployServer()
			fastmcp.AddTool(s, "keep", func(context.Context, struct{}) (string, error) { return "kept", nil })
			s.Disable(c.match)
			cl := serve(t, s)
			got := toolNames(t, cl)
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("tools = %v, want %v", got, c.want)
			}
		})
	}
}

func TestADisabledTransformedToolIsUnknownToCalls(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		match fastmcp.Match
		want  string
	}{
		"new name disabled": {fastmcp.Match{Names: []string{"ship"}}, "protocol: calling \"tools/call\": unknown tool \"ship\""},
		"old name disabled": {fastmcp.Match{Names: []string{"deploy"}}, "to eu"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := deployServer()
			s.Disable(c.match)
			cl := serve(t, s)
			if got := call(t, cl, "ship", map[string]any{"where": "eu"}); got != c.want {
				t.Errorf("call = %q, want %q", got, c.want)
			}
		})
	}
}

func TestEnableOnlySeesTransformedNames(t *testing.T) {
	t.Parallel()
	s := deployServer()
	fastmcp.AddTool(s, "other", func(context.Context, struct{}) (string, error) { return "", nil })
	s.EnableOnly(fastmcp.Match{Names: []string{"ship"}})
	if got := toolNames(t, serve(t, s)); !slices.Equal(got, []string{"ship"}) {
		t.Errorf("tools = %v, want [ship]", got)
	}
}

// postShip posts a tools/call for ship with the arguments JSON and the
// Mcp-Param-Region header value, and returns the status and body.
func postShip(t *testing.T, url, args, region string) (int, string) {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"ship","arguments":` + args + `}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "ship")
	if region != "" {
		req.Header.Set("Mcp-Param-Region", region)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got)
}

func TestARenamedArgumentKeepsItsHeaderCheck(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args, region string
		status       int
		body         string
	}{
		"matching header":  {`{"where":"us-west1"}`, "us-west1", http.StatusOK, "to us-west1"},
		"mismatched value": {`{"where":"us-west1"}`, "eu-west1", http.StatusBadRequest, ""},
		"missing header":   {`{"where":"us-west1"}`, "", http.StatusBadRequest, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			web := httptest.NewServer(deployServer().Handler())
			t.Cleanup(web.Close)
			status, body := postShip(t, web.URL, c.args, c.region)
			if status != c.status || !strings.Contains(body, c.body) {
				t.Errorf("got %d %s, want %d containing %q", status, body, c.status, c.body)
			}
		})
	}
}
