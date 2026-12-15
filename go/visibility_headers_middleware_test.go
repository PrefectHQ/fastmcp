package fastmcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
)

// stubCalls answers every tools/call itself, without calling next.
type stubCalls struct{ fastmcp.BaseMiddleware }

func (stubCalls) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "stubbed"}}}, nil
}

// rewriteRegion sets every call's region to eu-west1.
type rewriteRegion struct{ fastmcp.BaseMiddleware }

func (rewriteRegion) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	params := *req.Params
	params.Arguments = json.RawMessage(`{"region":"eu-west1"}`)
	rewritten := *req
	rewritten.Params = &params
	return next(ctx, &rewritten)
}

func echoRegion(_ context.Context, a regionArgs) (string, error) { return "got " + a.Region, nil }

// The headers are checked against the arguments the client sent, as
// go-sdk checks them before any middleware runs, whatever the middleware
// does with the call.
func TestParamHeadersAreCheckedAgainstWhatTheClientSent(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mw     fastmcp.Middleware
		opts   []fastmcp.ToolOption
		region string
		want   string
	}{
		"a stub, mismatched":               {stubCalls{}, nil, "eu-west1", "-32020"},
		"a stub, matching":                 {stubCalls{}, nil, "us-west1", "stubbed"},
		"a stub, versioned, mismatched":    {stubCalls{}, []fastmcp.ToolOption{fastmcp.Versioned("1.0")}, "eu-west1", "-32020"},
		"a rewrite, matching the client":   {rewriteRegion{}, nil, "us-west1", "got eu-west1"},
		"a rewrite, matching the rewrite":  {rewriteRegion{}, nil, "eu-west1", "-32020"},
		"a rewrite, versioned, mismatched": {rewriteRegion{}, []fastmcp.ToolOption{fastmcp.Versioned("1.0")}, "eu-west1", "-32020"},
		"a stub of a tool its checks deny": {stubCalls{}, []fastmcp.ToolOption{needsAdmin}, "eu-west1", "stubbed"},
		"a stub of a disabled tool":        {stubCalls{}, []fastmcp.ToolOption{internal}, "eu-west1", "stubbed"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("web", withTestStateKey(), quiet())
			fastmcp.AddTool(s, "deploy", echoRegion, c.opts...)
			s.Disable(fastmcp.Match{Tags: []string{"internal"}})
			s.AddMiddleware(c.mw)
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)

			got := postCall(t, web.URL, deployCall, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {c.region}})

			if !strings.Contains(got, c.want) {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

// A tool added through [fastmcp.Server.MCP] that an AuthMiddleware denies
// the caller answers as an unknown one, whatever its headers.
func TestAToolTheAuthMiddlewareDeniesAnswersEveryHeaderCheckAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	answers := map[string]string{}
	for name, build := range map[string]func(*fastmcp.Server){
		"added through MCP": addDirectDeploy,
		"own":               func(s *fastmcp.Server) { addDeploy(s) },
		"absent":            func(*fastmcp.Server) {},
	} {
		s := fastmcp.New("web", withTestStateKey(), quiet())
		build(s)
		s.AddMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("admin")))
		web := httptest.NewServer(s.Handler())
		t.Cleanup(web.Close)
		answers[name] = postCall(t, web.URL, deployCall, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}})
	}

	if answers["added through MCP"] != answers["absent"] || answers["own"] != answers["absent"] {
		t.Fatalf("%q", answers)
	}
}

// go-sdk reads the x-mcp-header keyword by its exact name, so a property
// that spells it in another case binds no header.
func TestAHeaderKeywordInAnotherCaseBindsNoHeader(t *testing.T) {
	t.Parallel()
	upper := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"region": {Type: "string", Extra: map[string]any{"X-MCP-Header": "Region"}},
	}}
	for name, build := range map[string]func(*fastmcp.Server){
		"own": func(s *fastmcp.Server) { fastmcp.AddTool(s, "deploy", echoRegion, fastmcp.InputSchema(upper)) },
		"mounted": func(s *fastmcp.Server) {
			child := fastmcp.New("child", withTestStateKey(), quiet())
			fastmcp.AddTool(child, "deploy", echoRegion, fastmcp.InputSchema(upper))
			s.Mount(child)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("web", withTestStateKey(), quiet())
			build(s)
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)

			if got := postCall(t, web.URL, deployCall, http.Header{"Mcp-Name": {"deploy"}}); !strings.Contains(got, "got us-west1") {
				t.Fatalf("got %s", got)
			}
		})
	}
}

type renameDeploy struct{ fastmcp.BaseMiddleware }

func (renameDeploy) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	params := *req.Params
	params.Name = "deploy"
	renamed := *req
	renamed.Params = &params
	return next(ctx, &renamed)
}

func TestMiddlewareRenameChecksTheTargetToolsHeaderBindings(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("deploy", withTestStateKey(), quiet())
	addDirectDeploy(s)
	s.AddMiddleware(renameDeploy{})
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)

	body := strings.Replace(deployCall, `"deploy"`, `"release"`, 1)
	got := postCall(t, web.URL, body, http.Header{"Mcp-Name": {"release"}, "Mcp-Param-Region": {"eu-west1"}})
	if !strings.HasPrefix(got, "Bad Request") || !strings.Contains(got, "-32020") {
		t.Fatalf("got %s, want HTTP 400 and a header mismatch", got)
	}
}
