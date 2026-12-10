package fastmcp_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// fixedProvider serves fixed lists, and answers every call, read, and get
// for a component in them with a result that names the provider.
type fixedProvider struct {
	fastmcp.BaseProvider
	name      string
	tools     []string
	resources []string
	templates []string
	prompts   []string
	listErr   error
}

func (p fixedProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	for _, name := range p.tools {
		out = append(out, &mcp.Tool{Name: name, Description: p.name, InputSchema: &jsonschema.Schema{Type: "object"}})
	}
	return out, p.listErr
}

func (p fixedProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if !slices.Contains(p.tools, req.Params.Name) {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: p.name}}}, true, nil
}

func (p fixedProvider) ListResources(context.Context) ([]*mcp.Resource, error) {
	var out []*mcp.Resource
	for _, uri := range p.resources {
		out = append(out, &mcp.Resource{URI: uri, Name: uri, Description: p.name})
	}
	return out, p.listErr
}

func (p fixedProvider) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	var out []*mcp.ResourceTemplate
	for _, tmpl := range p.templates {
		out = append(out, &mcp.ResourceTemplate{URITemplate: tmpl, Name: tmpl, Description: p.name})
	}
	return out, p.listErr
}

func (p fixedProvider) ReadResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	if !slices.Contains(p.resources, req.Params.URI) {
		return nil, false, nil
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{Text: p.name}}}, true, nil
}

func (p fixedProvider) ListPrompts(context.Context) ([]*mcp.Prompt, error) {
	var out []*mcp.Prompt
	for _, name := range p.prompts {
		out = append(out, &mcp.Prompt{Name: name, Description: p.name})
	}
	return out, p.listErr
}

func (p fixedProvider) GetPrompt(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	if !slices.Contains(p.prompts, req.Params.Name) {
		return nil, false, nil
	}
	return &mcp.GetPromptResult{Description: p.name, Messages: []*mcp.PromptMessage{}}, true, nil
}

// localAndProvided returns a server with its own tool, resource, template,
// and prompt named "shared" and "local", and two providers that serve
// "shared" and names of their own.
func localAndProvided() *fastmcp.Server {
	s := fastmcp.New("merged")
	for _, name := range []string{"shared", "local"} {
		fastmcp.AddTool(s, name, func(context.Context, struct{}) (string, error) { return "server", nil })
		fastmcp.AddPrompt(s, name, func(context.Context, struct{}) (string, error) { return "server", nil },
			fastmcp.Description("server"))
		fastmcp.AddResource(s, "test://"+name, func(context.Context) (string, error) { return "server", nil })
	}
	s.AddProvider(fixedProvider{
		name: "first", tools: []string{"shared", "first"}, resources: []string{"test://shared", "test://first"},
		templates: []string{"test://first/{id}"}, prompts: []string{"shared", "first"},
	})
	s.AddProvider(fixedProvider{
		name: "second", tools: []string{"first", "second"}, resources: []string{"test://first", "test://second"},
		templates: []string{"test://first/{id}", "test://second/{id}"}, prompts: []string{"first", "second"},
	})
	return s
}

func TestListsMergeProvidersSortedFirstWins(t *testing.T) {
	t.Parallel()
	cs := connect(t, localAndProvided())
	ctx := t.Context()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, x := range tools.Tools {
		got = append(got, x.Name+"="+x.Description)
	}
	for _, x := range resources.Resources {
		got = append(got, x.URI+"="+x.Description)
	}
	for _, x := range templates.ResourceTemplates {
		got = append(got, x.URITemplate+"="+x.Description)
	}
	for _, x := range prompts.Prompts {
		got = append(got, x.Name+"="+x.Description)
	}
	want := []string{
		"first=first", "local=", "second=second", "shared=",
		"test://first=first", "test://local=", "test://second=second", "test://shared=",
		"test://first/{id}=first", "test://second/{id}=second",
		"first=first", "local=server", "second=second", "shared=server",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestCallsGoToTheServerThenTheFirstProvider(t *testing.T) {
	t.Parallel()
	cs := connect(t, localAndProvided())
	ctx := t.Context()
	cases := map[string]string{"shared": "server", "first": "first", "second": "second"}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tool, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name})
			if err != nil {
				t.Fatal(err)
			}
			read, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "test://" + name})
			if err != nil {
				t.Fatal(err)
			}
			prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: name})
			if err != nil {
				t.Fatal(err)
			}

			text, _ := tool.Content[0].(*mcp.TextContent)
			got := []string{text.Text, read.Contents[0].Text, prompt.Description}
			if want := []string{want, want, want}; !slices.Equal(got, want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAProvidedReadGetsItsURIAndCacheFields(t *testing.T) {
	t.Parallel()
	cs := connect(t, localAndProvided())

	read, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "test://second"})
	if err != nil {
		t.Fatal(err)
	}

	if got := read.Contents[0].URI; got != "test://second" || read.CacheScope != "public" {
		t.Fatalf("got uri %q, scope %q", got, read.CacheScope)
	}
}

func TestNamesNobodyServesFallToTheSDK(t *testing.T) {
	t.Parallel()
	s := localAndProvided()
	addNoopTool(s, "direct")
	cs := connect(t, s)
	ctx := t.Context()

	_, direct := cs.CallTool(ctx, &mcp.CallToolParams{Name: "direct"})
	_, tool := cs.CallTool(ctx, &mcp.CallToolParams{Name: "missing"})
	_, read := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "test://missing"})
	_, prompt := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "missing"})

	if direct != nil || tool == nil || read == nil || prompt == nil {
		t.Fatalf("got direct %v, tool %v, read %v, prompt %v", direct, tool, read, prompt)
	}
}

func TestAProviderAddedWhileServingIsListed(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("live")
	cs := connect(t, s)

	s.AddProvider(fixedProvider{name: "late", tools: []string{"late"}})
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(tools.Tools) != 1 || tools.Tools[0].Name != "late" {
		t.Fatalf("got %v", tools.Tools)
	}
}

func TestAFailingProviderIsLeftOutOfTheList(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	s := fastmcp.New("partial", fastmcp.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	s.AddProvider(fixedProvider{name: "broken", tools: []string{"broken"}, listErr: errors.New("backend down")})
	s.AddProvider(fixedProvider{name: "working", tools: []string{"working"}})

	tools, err := connect(t, s).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(tools.Tools) != 1 || tools.Tools[0].Name != "working" || !strings.Contains(logs.String(), "backend down") {
		t.Fatalf("got %v, logs %s", tools.Tools, logs.String())
	}
}

func TestMergedListsPageByKey(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("paged", fastmcp.WithPageSize(2))
	fastmcp.AddTool(s, "b", func(context.Context, struct{}) (string, error) { return "", nil })
	fastmcp.AddTool(s, "d", func(context.Context, struct{}) (string, error) { return "", nil })
	s.AddProvider(fixedProvider{tools: []string{"a", "c", "e"}})
	cs := connect(t, s)

	var pages [][]string
	for cursor := ""; ; {
		res, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		var page []string
		for _, tool := range res.Tools {
			page = append(page, tool.Name)
		}
		pages = append(pages, page)
		if cursor = res.NextCursor; cursor == "" {
			break
		}
	}

	want := [][]string{{"a", "b"}, {"c", "d"}, {"e"}}
	if !slices.EqualFunc(pages, want, slices.Equal) {
		t.Fatalf("got %q", pages)
	}
}

func TestListsRefuseAnInvalidCursor(t *testing.T) {
	t.Parallel()
	cs := connect(t, fastmcp.New("paged"))

	_, err := cs.ListPrompts(t.Context(), &mcp.ListPromptsParams{Cursor: "not a cursor!"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}

func TestListsHideTheListChangedSentinel(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("sentinel")
	addNoopTool(s, "fastmcp.list-changed")

	tools, err := connect(t, s).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(tools.Tools) != 0 {
		t.Fatalf("got %v", tools.Tools)
	}
}

func TestBaseProviderServesNothing(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("empty")
	s.AddProvider(fastmcp.BaseProvider{})
	cs := connect(t, s)
	ctx := t.Context()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, callErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "x"})
	_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "test://x"})
	_, getErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "x"})

	empty := len(tools.Tools) + len(resources.Resources) + len(templates.ResourceTemplates) + len(prompts.Prompts)
	if empty != 0 || callErr == nil || readErr == nil || getErr == nil {
		t.Fatalf("got %d components, errors %v %v %v", empty, callErr, readErr, getErr)
	}
}

// directAndProvided returns a server with a tool, a prompt, and a resource
// named "x" added straight to the SDK through MCP, and a provider that
// serves the same names.
func directAndProvided() *fastmcp.Server {
	s := fastmcp.New("direct")
	s.MCP().AddTool(&mcp.Tool{Name: "x", Description: "server", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "server"}}}, nil
		})
	s.MCP().AddPrompt(&mcp.Prompt{Name: "x", Description: "server"},
		func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Description: "server", Messages: []*mcp.PromptMessage{}}, nil
		})
	s.MCP().AddResource(&mcp.Resource{URI: "test://x", Name: "x", Description: "server"},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "test://x", Text: "server"}}}, nil
		})
	s.AddProvider(fixedProvider{name: "provider", tools: []string{"x"}, prompts: []string{"x"}, resources: []string{"test://x"}})
	return s
}

func TestTheListedComponentIsTheOneCalled(t *testing.T) {
	t.Parallel()
	cs := connect(t, directAndProvided())
	ctx := t.Context()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "test://x"})
	if err != nil {
		t.Fatal(err)
	}

	text, _ := tool.Content[0].(*mcp.TextContent)
	got := []string{
		tools.Tools[0].Description, text.Text,
		prompts.Prompts[0].Description, prompt.Description,
		resources.Resources[0].Description, read.Contents[0].Text,
	}
	if want := slices.Repeat([]string{"server"}, 6); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestNewRefusesANegativePageSize(t *testing.T) {
	t.Parallel()

	got := panicMessage(func() { fastmcp.New("negative", fastmcp.WithPageSize(-1)) })

	if !strings.Contains(got, "page size -1") {
		t.Fatalf("got %q", got)
	}
}
