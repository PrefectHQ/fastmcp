package fastmcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

const headerCallMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}`

// deployCall is a tools/call body for deploy, with region us-west1.
const deployCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + headerCallMeta + `,"name":"deploy","arguments":{"region":"us-west1"}}}`

// postCall posts body as a tools/call with the 2026-07-28 standard
// headers, and extra over them, and returns the response's status text
// and body.
func postCall(t *testing.T, url, body string, extra http.Header) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	for k, v := range extra {
		req.Header[k] = v
	}
	resp, err := ownClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	return http.StatusText(resp.StatusCode) + " " + strings.TrimSpace(string(got))
}

// directRegionSchema is deploy's input schema, as a tool added through
// [fastmcp.Server.MCP] gives it.
var directRegionSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{"region": map[string]any{"type": "string", "x-mcp-header": "Region"}},
}

func addDirectDeploy(s *fastmcp.Server) {
	s.MCP().AddTool(&mcp.Tool{Name: "deploy", InputSchema: directRegionSchema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran"}}}, nil
	})
}

func addDeploy(s *fastmcp.Server, opts ...fastmcp.ToolOption) {
	fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ran", nil }, opts...)
}

var hiddenDeploys = map[string]func(*fastmcp.Server){
	"disabled": func(s *fastmcp.Server) {
		addDeploy(s)
		s.Disable(fastmcp.Match{Names: []string{"deploy"}})
	},
	"denied by its checks": func(s *fastmcp.Server) { addDeploy(s, needsAdmin) },
	"added through MCP, disabled": func(s *fastmcp.Server) {
		addDirectDeploy(s)
		s.Disable(fastmcp.Match{Names: []string{"deploy"}})
	},
	"versioned, disabled": func(s *fastmcp.Server) {
		addDeploy(s, fastmcp.Versioned("1.0"))
		s.Disable(fastmcp.Match{Names: []string{"deploy"}})
	},
	"without header bindings, disabled": func(s *fastmcp.Server) {
		fastmcp.AddTool(s, "deploy", hello)
		s.Disable(fastmcp.Match{Names: []string{"deploy"}})
	},
}

func TestAHiddenToolAnswersEveryHeaderCheckAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body   string
		header http.Header
	}{
		"mismatched param":                  {deployCall, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}},
		"missing param":                     {deployCall, http.Header{"Mcp-Name": {"deploy"}}},
		"escaped method":                    {strings.Replace(deployCall, `"tools/call"`, `"tools\/call"`, 1), http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}},
		"unicode-escaped method":            {strings.Replace(deployCall, `"tools/call"`, `"tools\u002fcall"`, 1), http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}},
		"another Mcp-Name":                  {deployCall, http.Header{"Mcp-Name": {"other"}, "Mcp-Param-Region": {"us-west1"}}},
		"repeated Mcp-Name":                 {deployCall, http.Header{"Mcp-Name": {"deploy", "deploy"}, "Mcp-Param-Region": {"us-west1"}}},
		"undecodable Mcp-Name":              {deployCall, http.Header{"Mcp-Name": {"=?base64?!!?="}, "Mcp-Param-Region": {"us-west1"}}},
		"missing Mcp-Name":                  {deployCall, http.Header{"Mcp-Param-Region": {"eu-west1"}}},
		"a batch":                           {"[" + deployCall + "]", http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}},
		"a name that is not a string":       {strings.Replace(deployCall, `"name":"deploy"`, `"name":5`, 1), http.Header{"Mcp-Name": {"5"}, "Mcp-Param-Region": {"eu-west1"}}},
		"unclosed Base64 Mcp-Name":          {deployCall, http.Header{"Mcp-Name": {"=?base64?ZGVwbG95"}, "Mcp-Param-Region": {"eu-west1"}}},
		"trailing data":                     {deployCall + ` x`, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}},
		"trailing object":                   {deployCall + `{}`, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}},
		"Base64 Mcp-Name, mismatched param": {deployCall, http.Header{"Mcp-Name": {"=?base64?ZGVwbG95?="}, "Mcp-Param-Region": {"eu-west1"}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			absent := fastmcp.New("web", withTestStateKey(), quiet())
			web := httptest.NewServer(absent.Handler())
			t.Cleanup(web.Close)
			want := postCall(t, web.URL, c.body, c.header)
			for hidden, build := range hiddenDeploys {
				s := fastmcp.New("web", withTestStateKey(), quiet())
				build(s)
				web := httptest.NewServer(s.Handler())
				t.Cleanup(web.Close)

				if got := postCall(t, web.URL, c.body, c.header); got != want {
					t.Errorf("%s: %s, absent: %s", hidden, got, want)
				}
			}
		})
	}
}

// A visible tool's headers are checked as go-sdk checks those of a tool
// added through [fastmcp.Server.MCP], down to the error's text.
func TestAToolsParamHeadersAreCheckedAsTheSDKChecksThem(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body   string
		header http.Header
	}{
		"matching":               {deployCall, http.Header{"Mcp-Param-Region": {"us-west1"}}},
		"mismatched":             {deployCall, http.Header{"Mcp-Param-Region": {"eu-west1"}}},
		"missing":                {deployCall, nil},
		"repeated":               {deployCall, http.Header{"Mcp-Param-Region": {"us-west1", "us-west1"}}},
		"undecodable":            {deployCall, http.Header{"Mcp-Param-Region": {"=?base64?!!?="}}},
		"Base64":                 {deployCall, http.Header{"Mcp-Param-Region": {"=?base64?dXMtd2VzdDE=?="}}},
		"for an absent argument": {strings.Replace(deployCall, `{"region":"us-west1"}`, `{}`, 1), http.Header{"Mcp-Param-Region": {"us-west1"}}},
		"for an object argument": {strings.Replace(deployCall, `"us-west1"`, `{"a":1}`, 1), http.Header{"Mcp-Param-Region": {"us-west1"}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{"Mcp-Name": {"deploy"}}
			for k, v := range c.header {
				header[k] = v
			}
			answers := map[string]string{}
			for kind, build := range map[string]func(*fastmcp.Server){
				"own":       func(s *fastmcp.Server) { addDeploy(s) },
				"versioned": func(s *fastmcp.Server) { addDeploy(s, fastmcp.Versioned("1.0")) },
				"direct":    addDirectDeploy,
			} {
				s := fastmcp.New("web", withTestStateKey(), quiet())
				build(s)
				web := httptest.NewServer(s.Handler())
				t.Cleanup(web.Close)
				answers[kind] = postCall(t, web.URL, c.body, header)
			}

			if answers["own"] != answers["versioned"] {
				t.Fatalf("own: %s\nversioned: %s\ndirect: %s", answers["own"], answers["versioned"], answers["direct"])
			}
			if name == "matching" || name == "Base64" {
				// FastMCP wraps typed string results; a tool added directly to the SDK keeps its raw result.
				if !strings.HasPrefix(answers["own"], "OK ") ||
					!strings.Contains(answers["own"], `"structuredContent":{"result":"ran"}`) ||
					!strings.HasPrefix(answers["direct"], "OK ") ||
					!strings.Contains(answers["direct"], `"content":[{"type":"text","text":"ran"}]`) ||
					strings.Contains(answers["direct"], `"structuredContent"`) {
					t.Fatalf("own: %s\ndirect: %s", answers["own"], answers["direct"])
				}
			} else if answers["own"] != answers["direct"] {
				t.Fatalf("own: %s\ndirect: %s", answers["own"], answers["direct"])
			}
		})
	}
}

// Arguments that are not an object leave the headers unchecked, as go-sdk
// leaves them, and fail the server's own validation instead.
func TestArgumentsThatAreNotAnObjectLeaveTheHeadersUnchecked(t *testing.T) {
	t.Parallel()
	body := strings.Replace(deployCall, `{"region":"us-west1"}`, `[1]`, 1)
	answers := map[string]string{}
	for kind, opts := range map[string][]fastmcp.ToolOption{"own": nil, "versioned": {fastmcp.Versioned("1.0")}} {
		s := fastmcp.New("web", withTestStateKey(), quiet())
		addDeploy(s, opts...)
		web := httptest.NewServer(s.Handler())
		t.Cleanup(web.Close)
		answers[kind] = postCall(t, web.URL, body, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"us-west1"}})
	}

	if answers["own"] != answers["versioned"] || !strings.Contains(answers["own"], "must be an object") {
		t.Fatalf("own: %s\nversioned: %s", answers["own"], answers["versioned"])
	}
}

func TestAToolKeepsItsHeaderBindingsInTheList(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey(), quiet())
	addDeploy(s)
	cs := connectHTTP(t, httptest.NewServer(s.Handler()).URL)

	res, err := cs.ListTools(t.Context(), nil)

	raw, _ := json.Marshal(res)
	if err != nil || !strings.Contains(string(raw), `"x-mcp-header":"Region"`) {
		t.Fatalf("%v %+v", err, res)
	}
}

// The tool is enabled again after the endpoint has seen the call and
// before the call reaches the routing: the call is checked as a visible
// tool's is. For the server's own tools, the middleware added through
// [fastmcp.Server.MCP] sees the name and headers the client sent.
func TestAToolEnabledWhileItsCallIsUnderWayIsCheckedAsAVisibleOne(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		build  func(*fastmcp.Server)
		header http.Header
		own    bool
	}{
		"own, another Mcp-Name":    {func(s *fastmcp.Server) { addDeploy(s) }, http.Header{"Mcp-Name": {"other"}, "Mcp-Param-Region": {"us-west1"}}, true},
		"own, mismatched param":    {func(s *fastmcp.Server) { addDeploy(s) }, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}, true},
		"direct, another Mcp-Name": {addDirectDeploy, http.Header{"Mcp-Name": {"other"}, "Mcp-Param-Region": {"us-west1"}}, false},
		"direct, mismatched param": {addDirectDeploy, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}, false},
		"direct, matching":         {addDirectDeploy, http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"us-west1"}}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			visible := fastmcp.New("web", withTestStateKey(), quiet())
			c.build(visible)
			web := httptest.NewServer(visible.Handler())
			t.Cleanup(web.Close)
			want := postCall(t, web.URL, deployCall, c.header)

			s := fastmcp.New("web", withTestStateKey(), quiet())
			c.build(s)
			s.Disable(fastmcp.Match{Names: []string{"deploy"}})
			var saw []string
			s.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					if call, ok := req.(*mcp.CallToolRequest); ok {
						saw = append(saw, call.Params.Name, call.Extra.Header.Get("Mcp-Name"))
						s.Enable(fastmcp.Match{Names: []string{"deploy"}})
					}
					return next(ctx, method, req)
				}
			})
			raced := httptest.NewServer(s.Handler())
			t.Cleanup(raced.Close)
			got := postCall(t, raced.URL, deployCall, c.header)

			if got != want || (c.own && len(saw) > 0 && (saw[0] != "deploy" || saw[1] != c.header.Get("Mcp-Name"))) {
				t.Fatalf("got %s, saw %q\nwant %s", got, saw, want)
			}
		})
	}
}

type countedLists struct {
	providedComponents
	lists *atomic.Int64
}

func (c countedLists) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	c.lists.Add(1)
	return c.providedComponents.ListTools(ctx)
}

func TestACallListsAProvidersToolsOnce(t *testing.T) {
	t.Parallel()
	var lists atomic.Int64
	s := fastmcp.New("web", withTestStateKey(), quiet())
	s.AddProvider(countedLists{lists: &lists})
	s.Disable(fastmcp.Match{Names: []string{"nothing"}})
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	body := strings.Replace(strings.Replace(deployCall, `"deploy"`, `"secret"`, 1), `{"region":"us-west1"}`, `{}`, 1)

	got := postCall(t, web.URL, body, http.Header{"Mcp-Name": {"secret"}})

	if n := lists.Load(); n != 1 || !strings.HasPrefix(got, "OK") {
		t.Fatalf("%d lists: %s", n, got)
	}
}
