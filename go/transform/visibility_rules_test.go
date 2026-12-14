package transform_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/transform"
)

type noArgs struct{}

// secretsServer serves the prompts secret and open, and the resources
// res://secret and res://open.
func secretsServer() *fastmcp.Server {
	s := fastmcp.New("secrets")
	fastmcp.AddPrompt(s, "secret", func(context.Context, noArgs) (string, error) { return "SECRET PROMPT", nil })
	fastmcp.AddPrompt(s, "open", func(context.Context, noArgs) (string, error) { return "open prompt", nil })
	fastmcp.AddResource(s, "res://secret", func(context.Context) (string, error) { return "SECRET RESOURCE", nil })
	fastmcp.AddResource(s, "res://open", func(context.Context) (string, error) { return "open resource", nil })
	return s
}

func TestCatalogToolsDoNotReachDisabledComponents(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		transform fastmcp.Transform
		tool      string
		args      map[string]any
	}{
		"get_prompt":    {transform.PromptsAsTools(), "get_prompt", map[string]any{"name": "secret"}},
		"read_resource": {transform.ResourcesAsTools(), "read_resource", map[string]any{"uri": "res://secret"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := secretsServer()
			s.Disable(fastmcp.Match{Names: []string{"secret", "res://secret"}})
			got := call(t, serve(t, s, c.transform), c.tool, c.args)
			if strings.Contains(got, "SECRET") || !strings.HasPrefix(got, "error: ") {
				t.Errorf("%s = %q, want an error", c.tool, got)
			}
		})
	}
}

// peek reads the prompt secret and the resource res://secret in-process.
func peek(ctx context.Context, _ noArgs) (string, error) {
	_, promptErr := fastmcp.GetPrompt(ctx, "secret", nil)
	_, readErr := fastmcp.ReadResource(ctx, "res://secret")
	return fmt.Sprintf("prompt: %v; resource: %v", promptErr, readErr), nil
}

func TestAHandlerOnATransformedServerCannotReachDisabledComponents(t *testing.T) {
	t.Parallel()
	s := secretsServer()
	fastmcp.AddTool(s, "peek", peek)
	fastmcp.AddTool(s, "unrelated", func(context.Context, noArgs) (string, error) { return "", nil })
	s.Disable(fastmcp.Match{Names: []string{"secret", "res://secret"}})
	cl := serve(t, s, transform.Tools(map[string]transform.ToolConfig{"unrelated": {Name: "renamed"}}))
	want := `prompt: not found: unknown prompt "secret"; resource: not found: Resource not found`
	if got := call(t, cl, "peek", nil); got != want {
		t.Errorf("peek = %q, want %q", got, want)
	}
}

// renamePrompt is a transform that serves the prompt from as to.
type renamePrompt struct {
	fastmcp.BaseTransform
	from, to string
}

func (r renamePrompt) ListPrompts(_ context.Context, ps []*mcp.Prompt) ([]*mcp.Prompt, error) {
	out := make([]*mcp.Prompt, len(ps))
	for i, p := range ps {
		if p.Name == r.from {
			renamed := *p
			renamed.Name = r.to
			p = &renamed
		}
		out[i] = p
	}
	return out, nil
}

func (r renamePrompt) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	switch req.Params.Name {
	case r.from:
		return nil, false, nil
	case r.to:
		params := *req.Params
		params.Name = r.from
		renamed := *req
		renamed.Params = &params
		return next(ctx, &renamed)
	}
	return next(ctx, req)
}

// getPrompt gets the prompt name and returns its text or the error.
func getPrompt(t *testing.T, c *client.Client, name string) string {
	t.Helper()
	res, err := c.GetPrompt(t.Context(), name, nil)
	if err != nil {
		return err.Error()
	}
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	return text.Text
}

func TestARenamedPromptIsDisabledUnderItsNewName(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		disabled string
		listed   []string
		get      string
	}{
		"new name disabled": {"renamed", []string{"open"}, `calling "prompts/get": unknown prompt "renamed"`},
		"old name disabled": {"secret", []string{"open", "renamed"}, "SECRET PROMPT"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := secretsServer()
			s.Disable(fastmcp.Match{Names: []string{c.disabled}})
			cl := serve(t, s, renamePrompt{from: "secret", to: "renamed"})
			prompts, err := cl.ListPrompts(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var listed []string
			for _, p := range prompts {
				listed = append(listed, p.Name)
			}
			slices.Sort(listed)
			if !slices.Equal(listed, c.listed) {
				t.Errorf("prompts = %v, want %v", listed, c.listed)
			}
			if got := getPrompt(t, cl, "renamed"); got != c.get {
				t.Errorf("get renamed = %q, want %q", got, c.get)
			}
		})
	}
}

func TestANewestVersionDisabledAfterATransformFallsBack(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		configs map[string]transform.ToolConfig
		name    string
	}{
		"no-op transform": {map[string]transform.ToolConfig{}, "v"},
		"renamed":         {map[string]transform.ToolConfig{"v": {Name: "w"}}, "w"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("versions")
			fastmcp.AddTool(s, "v", func(context.Context, noArgs) (string, error) { return "one", nil }, fastmcp.Versioned("1.0"))
			fastmcp.AddTool(s, "v", func(context.Context, noArgs) (string, error) { return "two", nil }, fastmcp.Versioned("2.0"))
			s.Disable(fastmcp.Match{Keys: []string{fastmcp.ComponentKey("tool", c.name, "2.0")}})
			cl := serve(t, s, transform.Tools(c.configs))
			tools, err := cl.ListTools(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var listed []string
			for _, tool := range tools {
				listed = append(listed, tool.Name+"@"+fastmcp.ComponentVersion(tool.Meta))
			}
			if want := []string{c.name + "@1.0"}; !slices.Equal(listed, want) {
				t.Errorf("tools = %v, want %v", listed, want)
			}
			if got := call(t, cl, c.name, nil); got != "one" {
				t.Errorf("call %s = %q, want one", c.name, got)
			}
		})
	}
}

func TestCallerRulesApplyAfterTransforms(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		serverRule bool
		configs    map[string]transform.ToolConfig
		hidden     string
	}{
		"with a server rule":  {true, map[string]transform.ToolConfig{}, "secret"},
		"on the renamed name": {false, map[string]transform.ToolConfig{"secret": {Name: "pub"}}, "pub"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("callers")
			fastmcp.AddTool(s, "secret", func(context.Context, noArgs) (string, error) { return "SECRET RAN", nil })
			fastmcp.AddTool(s, "hide", func(ctx context.Context, _ noArgs) (string, error) {
				return "done", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{c.hidden}})
			})
			if c.serverRule {
				s.Disable(fastmcp.Match{Names: []string{"something-else"}})
			}
			cl := serve(t, s, transform.Tools(c.configs))
			if got := call(t, cl, "hide", nil); got != "done" {
				t.Fatalf("hide = %q", got)
			}
			if slices.Contains(toolNames(t, cl), c.hidden) {
				t.Errorf("%s is listed", c.hidden)
			}
			want := fmt.Sprintf("protocol: calling \"tools/call\": unknown tool %q", c.hidden)
			if got := call(t, cl, c.hidden, nil); got != want {
				t.Errorf("call %s = %q, want %q", c.hidden, got, want)
			}
		})
	}
}

// boundSchema binds the region argument to the Mcp-Param-Region header.
var boundSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{"region": map[string]any{"type": "string", "x-mcp-header": "Region"}},
}

// addSDKTool adds deploy, which binds a header, through Server.MCP.
func addSDKTool(s *fastmcp.Server) {
	s.MCP().AddTool(&mcp.Tool{Name: "deploy", InputSchema: boundSchema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran"}}}, nil
	})
}

// postCall posts a tools/call for name with args and the Mcp-Param-Region
// header region, and returns the status and body.
func postCall(t *testing.T, url, name, args, region string) (int, string) {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"` + name + `","arguments":` + args + `}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", name)
	req.Header.Set("Mcp-Param-Region", region)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got)
}

func TestAHiddenSDKToolAnswersAMismatchedHeaderAsUnknown(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		setup func(*fastmcp.Server)
		want  string
	}{
		"absent": {func(s *fastmcp.Server) {
			s.AddTransform(transform.Tools(map[string]transform.ToolConfig{}))
		}, `unknown tool \"deploy\"`},
		"disabled by a tag a transform adds": {func(s *fastmcp.Server) {
			addSDKTool(s)
			s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"deploy": {Tags: []string{"secret"}}}))
			s.Disable(fastmcp.Match{Tags: []string{"secret"}})
		}, `unknown tool \"deploy\"`},
		"renamed away and called by its old name": {func(s *fastmcp.Server) {
			addSDKTool(s)
			s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"deploy": {Name: "ship"}}))
		}, `unknown tool \"deploy\"`},
		"shown": {func(s *fastmcp.Server) {
			addSDKTool(s)
			s.AddTransform(transform.Tools(map[string]transform.ToolConfig{}))
		}, "header mismatch"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("oracle")
			c.setup(s)
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)
			if _, body := postCall(t, web.URL, "deploy", `{"region":"us-west1"}`, "eu-west1"); !strings.Contains(body, c.want) {
				t.Errorf("body = %s, want %s", body, c.want)
			}
		})
	}
}

func TestAMountedToolWithARenamedHeaderArgumentChecksTheHeaderOnce(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		region string
		status int
		body   string
	}{
		"matching":   {"us-west1", http.StatusOK, "to us-west1"},
		"mismatched": {"eu-west1", http.StatusBadRequest, "header mismatch"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := fastmcp.New("child")
			fastmcp.AddTool(child, "deploy", func(_ context.Context, a regionArgs) (string, error) { return "to " + a.Region, nil })
			parent := fastmcp.New("parent")
			parent.Mount(child)
			parent.AddTransform(transform.Tools(map[string]transform.ToolConfig{
				"deploy": {Name: "ship", Arguments: map[string]transform.Arg{"region": {Name: "where"}}},
			}))
			web := httptest.NewServer(parent.Handler())
			t.Cleanup(web.Close)
			status, body := postCall(t, web.URL, "ship", `{"where":"us-west1"}`, c.region)
			if status != c.status || !strings.Contains(body, c.body) {
				t.Errorf("got %d %s, want %d containing %q", status, body, c.status, c.body)
			}
		})
	}
}

// peekRenamed gets the prompt renamed in-process.
func peekRenamed(ctx context.Context, _ noArgs) (string, error) {
	res, err := fastmcp.GetPrompt(ctx, "renamed", nil)
	if err != nil {
		return err.Error(), nil //nolint:nilerr // the tool reports the error it got
	}
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	return text.Text, nil
}

func TestPromptsReachedFromToolsAreJudgedByTheirRenamedName(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		disabled, want string
	}{
		"new name disabled": {"renamed", `unknown prompt "renamed"`},
		"old name disabled": {"secret", "SECRET PROMPT"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := secretsServer()
			fastmcp.AddTool(s, "peek", peekRenamed)
			s.Disable(fastmcp.Match{Names: []string{c.disabled}})
			cl := serve(t, s, renamePrompt{from: "secret", to: "renamed"}, transform.PromptsAsTools())
			got := map[string]string{
				"peek":       call(t, cl, "peek", nil),
				"get_prompt": call(t, cl, "get_prompt", map[string]any{"name": "renamed"}),
			}
			for tool, text := range got {
				if !strings.Contains(text, c.want) {
					t.Errorf("%s = %q, want it to contain %q", tool, text, c.want)
				}
			}
		})
	}
}

// ambiguous is a transform that lists the tool from under each name in
// to. Listed alone, it fails or panics instead, when fail or panic is set.
type ambiguous struct {
	fastmcp.BaseTransform
	from        string
	to          []string
	fail, panic bool
}

func (a ambiguous) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	alone := len(tools) == 1 && tools[0].Name == a.from
	switch {
	case a.panic && alone:
		panic("listing")
	case a.fail && alone:
		return nil, errors.New("listing")
	}
	var out []*mcp.Tool
	for _, tool := range tools {
		if tool.Name != a.from {
			out = append(out, tool)
			continue
		}
		for _, name := range a.to {
			renamed := *tool
			renamed.Name = name
			out = append(out, &renamed)
		}
	}
	return out, nil
}

func (a ambiguous) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if !slices.Contains(a.to, name) {
		return next(ctx, name)
	}
	tool, ok := next(ctx, a.from)
	if ok && tool.Definition != nil {
		renamed := *tool.Definition
		renamed.Name = name
		tool.Definition = &renamed
	}
	return tool, ok
}

func TestToolAliasesHaveIndependentVisibility(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		disabled []string
		listed   []string
		a, b     string
	}{
		"first":  {[]string{"a"}, []string{"b"}, `protocol: calling "tools/call": unknown tool "a"`, "deployed"},
		"second": {[]string{"b"}, []string{"a"}, "deployed", `protocol: calling "tools/call": unknown tool "b"`},
		"source": {[]string{"deploy"}, []string{"a", "b"}, "deployed", "deployed"},
		"both":   {[]string{"a", "b"}, nil, `protocol: calling "tools/call": unknown tool "a"`, `protocol: calling "tools/call": unknown tool "b"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("aliases")
			fastmcp.AddTool(s, "deploy", func(context.Context, noArgs) (string, error) { return "deployed", nil })
			s.Disable(fastmcp.Match{Names: c.disabled})
			cl := serve(t, s, ambiguous{from: "deploy", to: []string{"a", "b"}})
			if got := toolNames(t, cl); !slices.Equal(got, c.listed) {
				t.Errorf("tools = %v, want %v", got, c.listed)
			}
			if got := call(t, cl, "a", nil); got != c.a {
				t.Errorf("call a = %q, want %q", got, c.a)
			}
			if got := call(t, cl, "b", nil); got != c.b {
				t.Errorf("call b = %q, want %q", got, c.b)
			}
		})
	}
}

func TestAnUnknownTransformedFormIsHidden(t *testing.T) {
	t.Parallel()
	for name, tr := range map[string]ambiguous{
		"failure": {from: "deploy", to: []string{"ship"}, fail: true},
		"panic":   {from: "deploy", to: []string{"ship"}, panic: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("ambiguous")
			fastmcp.AddTool(s, "deploy", func(context.Context, noArgs) (string, error) { return "deployed", nil })
			fastmcp.AddTool(s, "other", func(context.Context, noArgs) (string, error) { return "", nil })
			s.Disable(fastmcp.Match{Names: []string{"deploy"}})
			cl := serve(t, s, tr)
			if got := toolNames(t, cl); !slices.Equal(got, []string{"other"}) {
				t.Errorf("tools = %v, want [other]", got)
			}
			if got := call(t, cl, "ship", nil); got != `protocol: calling "tools/call": unknown tool "ship"` {
				t.Errorf("call ship = %q, want unknown tool", got)
			}
		})
	}
}

func TestATemplateIsDisabledUnderItsTransformedForm(t *testing.T) {
	t.Parallel()
	s := secretsServer()
	fastmcp.AddResourceTemplate(s, "note://{id}", func(context.Context, struct {
		ID string `json:"id"`
	},
	) (string, error) {
		return "note", nil
	})
	s.Disable(fastmcp.Match{Names: []string{"note://{id}"}})
	templates, err := serve(t, s, transform.PromptsAsTools()).ListResourceTemplates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(templates) != 0 {
		t.Errorf("templates = %v, want none", templates)
	}
}

func TestAHandlersCallIsNotCheckedAgainstTheClientsHeaders(t *testing.T) {
	t.Parallel()
	s := deployServer()
	fastmcp.AddTool(s, "relay", func(ctx context.Context, a regionArgs) (string, error) {
		res, err := fastmcp.CallTool(ctx, "ship", map[string]any{"where": "eu-west1"})
		if err != nil {
			return "", err
		}
		text, _ := res.Content[0].(*mcp.TextContent)
		return a.Region + " relayed " + text.Text, nil
	})
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	status, body := postCall(t, web.URL, "relay", `{"region":"us-west1"}`, "us-west1")
	if status != http.StatusOK || !strings.Contains(body, "us-west1 relayed to eu-west1") {
		t.Errorf("got %d %s", status, body)
	}
}

// answering is middleware that answers a tools/call of any tool but other
// itself, with the result of a call it makes in-process to other.
type answering struct{ fastmcp.BaseMiddleware }

func (answering) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if call, ok := req.(*mcp.CallToolRequest); !ok || call.Params.Name == "other" {
		return next(ctx, method, req)
	}
	return fastmcp.CallTool(ctx, "other", nil)
}

func TestACallMiddlewareAnswersHasItsHeadersChecked(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		name, args string
	}{
		"own tool":     {"deploy", `{"region":"us-west1"}`},
		"renamed tool": {"ship", `{"where":"us-west1"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("answered")
			fastmcp.AddTool(s, "deploy", func(_ context.Context, a regionArgs) (string, error) { return "to " + a.Region, nil })
			fastmcp.AddTool(s, "other", func(context.Context, noArgs) (string, error) { return "other", nil })
			if c.name == "ship" {
				s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
					"deploy": {Name: "ship", Arguments: map[string]transform.Arg{"region": {Name: "where"}}},
				}))
			}
			s.AddMiddleware(answering{})
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)
			status, body := postCall(t, web.URL, c.name, c.args, "eu-west1")
			if status != http.StatusBadRequest || !strings.Contains(body, "header mismatch") {
				t.Errorf("got %d %s, want a header mismatch", status, body)
			}
		})
	}
}

func TestASearchDoesNotReachADisabledTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("search")
	fastmcp.AddTool(s, "secret", func(context.Context, noArgs) (string, error) { return "SECRET RAN", nil })
	fastmcp.AddTool(s, "open", func(context.Context, noArgs) (string, error) { return "open ran", nil })
	s.Disable(fastmcp.Match{Names: []string{"secret"}})
	cl := serve(t, s, transform.RegexSearch(transform.SearchOptions{}))
	if got, want := toolNames(t, cl), []string{"call_tool", "search_tools"}; !slices.Equal(got, want) {
		t.Errorf("tools = %v, want %v", got, want)
	}
	if got := call(t, cl, "search_tools", map[string]any{"pattern": "."}); strings.Contains(got, "secret") {
		t.Errorf("search_tools = %q, want no secret", got)
	}
	if got, want := call(t, cl, "call_tool", map[string]any{"name": "secret"}), `error: unknown tool "secret"`; got != want {
		t.Errorf("call_tool secret = %q, want %q", got, want)
	}
}

func TestATransformedCallReachesTheTwinOfADisabledTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("parent")
	fastmcp.AddTool(s, "dup", func(context.Context, noArgs) (string, error) { return "parent", nil }, fastmcp.Tags("old"))
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "dup", func(context.Context, noArgs) (string, error) { return "child", nil })
	s.Mount(child)
	s.Disable(fastmcp.Match{Tags: []string{"old"}})
	if got := call(t, serve(t, s, transform.Tools(map[string]transform.ToolConfig{})), "dup", nil); got != "child" {
		t.Errorf("call dup = %q, want child", got)
	}
}
