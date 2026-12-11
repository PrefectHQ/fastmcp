package fastmcp_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

func TestNamespaceNamesAndURIs(t *testing.T) {
	t.Parallel()
	ns := fastmcp.Namespace("math")
	cases := map[string]struct{ got, want string }{
		"name":            {ns.Name("add"), "math_add"},
		"uri":             {ns.URI("data://info"), "data://math/info"},
		"template":        {ns.URI("data://{id}"), "data://math/{id}"},
		"uri with no ://": {ns.URI("urn:example:config"), "urn:example:config"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.got != c.want {
				t.Fatalf("got %q, want %q", c.got, c.want)
			}
		})
	}
}

func TestAnEmptyNamespaceLeavesTheProviderAsItIs(t *testing.T) {
	t.Parallel()
	p := &lifespanProvider{}

	if got := fastmcp.Namespace("").Provider(p); got != fastmcp.Provider(p) {
		t.Fatalf("got %#v", got)
	}
}

// linkingProvider serves a tool and a prompt that answer with a link to
// data://report, a resource there, and a resource whose URI has no "://".
type linkingProvider struct{ fastmcp.BaseProvider }

func (linkingProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "report", InputSchema: map[string]any{"type": "object"}}}, nil
}

func (linkingProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "report" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "see"},
		&mcp.ResourceLink{URI: "data://report", Name: "report"},
	}}, true, nil
}

func (linkingProvider) ListPrompts(context.Context) ([]*mcp.Prompt, error) {
	return []*mcp.Prompt{{Name: "report"}}, nil
}

func (linkingProvider) GetPrompt(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	if req.Params.Name != "report" {
		return nil, false, nil
	}
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{
		{Role: "user", Content: &mcp.TextContent{Text: "see"}},
		{Role: "user", Content: &mcp.ResourceLink{URI: "data://report", Name: "report"}},
	}}, true, nil
}

func (linkingProvider) ListResources(context.Context) ([]*mcp.Resource, error) {
	return []*mcp.Resource{{URI: "data://report", Name: "report"}, {URI: "urn:report", Name: "urn"}}, nil
}

func (linkingProvider) ReadResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	switch req.Params.URI {
	case "data://report":
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
			{URI: "data://report", Text: "body"},
			{URI: "data://report/appendix", Text: "more"},
		}}, true, nil
	case "urn:report":
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "urn:report", Text: "urn"}}}, true, nil
	}
	return nil, false, nil
}

func TestNamespaceRewritesResourceLinksAndContents(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("links")
	s.AddProvider(linkingProvider{}, fastmcp.WithNamespace("ops"))
	cs := connect(t, s)
	ctx := t.Context()

	tool := callTool(t, cs, "ops_report", nil)
	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "ops_report"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://ops/report"})
	if err != nil {
		t.Fatal(err)
	}
	urn := readContents(t, s, "urn:report")

	toolLink, _ := tool.Content[1].(*mcp.ResourceLink)
	promptLink, _ := prompt.Messages[1].Content.(*mcp.ResourceLink)
	if toolLink.URI != "data://ops/report" || promptLink.URI != "data://ops/report" {
		t.Fatalf("tool link %q, prompt link %q", toolLink.URI, promptLink.URI)
	}
	uris := []string{read.Contents[0].URI, read.Contents[1].URI, urn.URI}
	if want := []string{"data://ops/report", "data://report/appendix", "urn:report"}; !slices.Equal(uris, want) {
		t.Fatalf("contents %q", uris)
	}
}

func TestNamespaceLeavesFailedAndUnservedResultsAlone(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("links")
	s.AddProvider(fixedProvider{name: "inner"}, fastmcp.WithNamespace("ops"))
	cs := connect(t, s)
	ctx := t.Context()

	_, toolErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "ops_missing"})
	_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "ops_missing"})
	_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://ops/missing"})

	if toolErr == nil || promptErr == nil || readErr == nil {
		t.Fatalf("tool %v, prompt %v, read %v", toolErr, promptErr, readErr)
	}
}

func TestToolNamesRenameAProvidersTools(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("renamed")
	s.AddProvider(fixedProvider{name: "inner", tools: []string{"get", "put"}},
		fastmcp.WithToolNames(map[string]string{"get": "fetch"}))
	cs := connect(t, s)

	fetched := callTool(t, cs, "fetch", nil)
	put := callTool(t, cs, "put", nil)
	_, oldErr := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get"})

	if fetched.IsError || put.IsError || oldErr == nil {
		t.Fatalf("fetch %+v, put %+v, get %v", fetched, put, oldErr)
	}
	if names := listedNames(t, s); !slices.Equal(names[0], []string{"fetch", "put"}) {
		t.Fatalf("tools %q", names[0])
	}
}

func TestANamespacedProviderStartsAndStopsWithTheServer(t *testing.T) {
	t.Parallel()
	events := make(chan string, 2)
	s := fastmcp.New("lifespan")
	s.AddProvider(lifespanProvider{events: events}, fastmcp.WithNamespace("ns"))

	err := errors.Join(s.Start(t.Context()), s.Shutdown(t.Context()))

	if got := []string{<-events, <-events}; err != nil || !slices.Equal(got, []string{"start", "stop"}) {
		t.Fatalf("got %q, %v", got, err)
	}
}

// failingSkills is a provider whose skill catalog fails to load.
type failingSkills struct{ fastmcp.BaseProvider }

func (failingSkills) Skills(context.Context) (map[string]*skills.Skill, error) { return nil, errBoom }

func TestANamespacedSkillSourceThatFailsListsNoSkills(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "own", nil))
	s.AddProvider(failingSkills{}, fastmcp.WithNamespace("ns"))

	if uris := listedURIs(t, s); !slices.Equal(uris, []string{"skill://own/SKILL.md"}) {
		t.Fatalf("uris %q", uris)
	}
}
