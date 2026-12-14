package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// renaming serves tools as t_<name>, prompts as p_<name>, and resources
// and templates at view:// in place of data://, and nothing by the names
// below it.
type renaming struct{ fastmcp.BaseTransform }

func (renaming) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	out := make([]*mcp.Tool, len(tools))
	for i, t := range tools {
		c := *t
		c.Name = "t_" + t.Name
		out[i] = &c
	}
	return out, nil
}

func (renaming) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	inner, ok := strings.CutPrefix(name, "t_")
	if !ok {
		return fastmcp.Tool{}, false
	}
	tool, found := next(ctx, inner)
	if found && tool.Definition != nil {
		c := *tool.Definition
		c.Name = name
		tool.Definition = &c
	}
	return tool, found
}

func (renaming) ListPrompts(_ context.Context, prompts []*mcp.Prompt) ([]*mcp.Prompt, error) {
	out := make([]*mcp.Prompt, len(prompts))
	for i, p := range prompts {
		c := *p
		c.Name = "p_" + p.Name
		out[i] = &c
	}
	return out, nil
}

func (renaming) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	inner, ok := strings.CutPrefix(req.Params.Name, "p_")
	if !ok {
		return nil, false, nil
	}
	params := *req.Params
	params.Name = inner
	r := *req
	r.Params = &params
	return next(ctx, &r)
}

func (renaming) ListResources(_ context.Context, resources []*mcp.Resource) ([]*mcp.Resource, error) {
	out := make([]*mcp.Resource, len(resources))
	for i, r := range resources {
		c := *r
		c.URI = strings.Replace(r.URI, "data://", "view://", 1)
		out[i] = &c
	}
	return out, nil
}

func (renaming) ListResourceTemplates(_ context.Context, templates []*mcp.ResourceTemplate) ([]*mcp.ResourceTemplate, error) {
	out := make([]*mcp.ResourceTemplate, len(templates))
	for i, t := range templates {
		c := *t
		c.URITemplate = strings.Replace(t.URITemplate, "data://", "view://", 1)
		out[i] = &c
	}
	return out, nil
}

func (renaming) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.ReadResourceFunc) (*mcp.ReadResourceResult, bool, error) {
	rest, ok := strings.CutPrefix(req.Params.URI, "view://")
	if !ok {
		return nil, false, nil
	}
	params := *req.Params
	params.URI = "data://" + rest
	r := *req
	r.Params = &params
	return next(ctx, &r)
}

// renamedServer returns a server with a tool, a prompt, a resource, and a
// template of its own, and a provider's, all through renaming.
func renamedServer() *fastmcp.Server {
	s := fastmcp.New("renamed")
	addComponents(s)
	s.AddProvider(fixedProvider{name: "provided", tools: []string{"remote"}, resources: []string{"data://remote"}, prompts: []string{"remote"}})
	s.AddTransform(renaming{})
	return s
}

// addComponents gives s a tool, a prompt, a resource, and a template.
func addComponents(s *fastmcp.Server) {
	fastmcp.AddTool(s, "add", func(_ context.Context, in struct {
		A int `json:"a"`
	},
	) (string, error) {
		return strings.Repeat("+", in.A), nil
	})
	fastmcp.AddPrompt(s, "greet", func(context.Context, struct{}) (string, error) { return "hi", nil })
	fastmcp.AddResource(s, "data://info", func(context.Context) (string, error) { return "info", nil })
	fastmcp.AddResourceTemplate(s, "data://items/{id}", func(_ context.Context, p struct {
		ID string `json:"id"`
	},
	) (string, error) {
		return "item " + p.ID, nil
	})
}

func TestServerTransformsChangeEveryList(t *testing.T) {
	t.Parallel()
	cs := connect(t, renamedServer())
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
	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := [][]string{
		toolNames(tools.Tools),
		mapNames(prompts.Prompts, func(p *mcp.Prompt) string { return p.Name }),
		mapNames(resources.Resources, func(r *mcp.Resource) string { return r.URI }),
		mapNames(templates.ResourceTemplates, func(r *mcp.ResourceTemplate) string { return r.URITemplate }),
	}
	want := [][]string{{"t_add", "t_remote"}, {"p_greet", "p_remote"}, {"view://info", "view://remote"}, {"view://items/{id}"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func mapNames[T any](items []T, name func(T) string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = name(item)
	}
	return out
}

func TestServerTransformsServeTheNamesTheyList(t *testing.T) {
	t.Parallel()
	cs := connect(t, renamedServer())
	ctx := t.Context()

	own := textOf(t, callTool(t, cs, "t_add", map[string]int{"a": 2}))
	provided := textOf(t, callTool(t, cs, "t_remote", nil))
	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "p_greet"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "view://items/7"})
	if err != nil {
		t.Fatal(err)
	}

	text, _ := prompt.Messages[0].Content.(*mcp.TextContent)
	got := []string{own, provided, text.Text, read.Contents[0].Text}
	if want := []string{"++", "provided", "hi", "item 7"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestServerTransformsHideTheNamesBelowThem(t *testing.T) {
	t.Parallel()
	cs := connect(t, renamedServer())
	ctx := t.Context()

	_, toolErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "add", Arguments: map[string]int{"a": 1}})
	_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet"})
	_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://info"})
	_, missingErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "view://missing"})
	_, unknownPrompt := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "p_missing"})

	for _, err := range []error{toolErr, promptErr, readErr, missingErr, unknownPrompt} {
		if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("got %v, want an invalid-params error", err)
		}
	}
}

func TestServerTransformsPassComponentErrorsOn(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("failing")
	fastmcp.AddPrompt(s, "bad", func(context.Context, struct{}) (string, error) { return "", errors.New("prompt failed") })
	fastmcp.AddResource(s, "data://bad", func(context.Context) (string, error) { return "", errors.New("read failed") })
	s.AddTransform(renaming{})
	cs := connect(t, s)
	ctx := t.Context()

	_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "p_bad"})
	_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "view://bad"})

	if promptErr == nil || !strings.Contains(promptErr.Error(), "prompt failed") ||
		readErr == nil || !strings.Contains(readErr.Error(), "read failed") {
		t.Fatalf("prompt %v, read %v", promptErr, readErr)
	}
}

func TestProviderTransformsApplyBeforeTheNamespace(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("gateway")
	s.AddProvider(fixedProvider{name: "inner", tools: []string{"get"}, resources: []string{"data://doc"}, prompts: []string{"ask"}},
		fastmcp.WithTransforms(renaming{}), fastmcp.WithNamespace("ns"))
	s.AddProvider(fixedProvider{name: "next", tools: []string{"ns_t_other", "ns_plain"}})
	cs := connect(t, s)
	ctx := t.Context()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	called := textOf(t, callTool(t, cs, "ns_t_get", nil))
	other := textOf(t, callTool(t, cs, "ns_t_other", nil)) + textOf(t, callTool(t, cs, "ns_plain", nil))
	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "ns_p_ask"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "view://ns/doc"})
	if err != nil {
		t.Fatal(err)
	}

	got := []string{strings.Join(toolNames(tools.Tools), ","), called, other, prompt.Description, read.Contents[0].Text}
	if want := []string{"ns_plain,ns_t_get,ns_t_other", "inner", "nextnext", "inner", "inner"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestProviderTransformsListEveryKind(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("gateway")
	s.AddProvider(fixedProvider{name: "inner", templates: []string{"data://{id}"}, prompts: []string{"ask"}},
		fastmcp.WithTransforms(renaming{}))
	cs := connect(t, s)
	ctx := t.Context()

	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	if templates.ResourceTemplates[0].URITemplate != "view://{id}" || prompts.Prompts[0].Name != "p_ask" {
		t.Fatalf("templates %+v, prompts %+v", templates.ResourceTemplates[0], prompts.Prompts[0])
	}
}

// brokenLists is a transform whose lists fail.
type brokenLists struct{ fastmcp.BaseTransform }

var errTransformList = errors.New("the list failed")

func (brokenLists) ListTools(context.Context, []*mcp.Tool) ([]*mcp.Tool, error) {
	return nil, errTransformList
}

func (brokenLists) ListResources(context.Context, []*mcp.Resource) ([]*mcp.Resource, error) {
	return nil, errTransformList
}

func (brokenLists) ListResourceTemplates(context.Context, []*mcp.ResourceTemplate) ([]*mcp.ResourceTemplate, error) {
	return nil, errTransformList
}

func (brokenLists) ListPrompts(context.Context, []*mcp.Prompt) ([]*mcp.Prompt, error) {
	return nil, errTransformList
}

func TestAServerTransformsFailingListFailsTheList(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("failing")
	s.AddTransform(brokenLists{})
	cs := connect(t, s)
	ctx := t.Context()

	_, toolsErr := cs.ListTools(ctx, nil)
	_, resourcesErr := cs.ListResources(ctx, nil)
	_, templatesErr := cs.ListResourceTemplates(ctx, nil)
	_, promptsErr := cs.ListPrompts(ctx, nil)

	for _, err := range []error{toolsErr, resourcesErr, templatesErr, promptsErr} {
		if err == nil {
			t.Error("a list succeeded")
		}
	}
}

func TestAProviderTransformsFailingListLeavesTheProviderOut(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("failing")
	addComponents(s)
	s.AddProvider(fixedProvider{name: "p", tools: []string{"x"}, resources: []string{"data://x"}, templates: []string{"data://x/{id}"}, prompts: []string{"x"}},
		fastmcp.WithTransforms(brokenLists{}))
	s.AddProvider(fixedProvider{name: "broken", tools: []string{"y"}, listErr: errTransformList}, fastmcp.WithTransforms(fastmcp.BaseTransform{}))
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

	got := []int{len(tools.Tools), len(resources.Resources), len(templates.ResourceTemplates), len(prompts.Prompts)}
	if want := []int{1, 1, 1, 1}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestProviderListErrorsPassThroughEveryKind(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("failing")
	s.AddProvider(fixedProvider{
		name: "broken", resources: []string{"data://x"}, templates: []string{"data://x/{id}"}, prompts: []string{"x"},
		listErr: errTransformList,
	}, fastmcp.WithTransforms(fastmcp.BaseTransform{}))
	cs := connect(t, s)
	ctx := t.Context()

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

	if len(resources.Resources)+len(templates.ResourceTemplates)+len(prompts.Prompts) != 0 {
		t.Fatalf("resources %v, templates %v, prompts %v", resources.Resources, templates.ResourceTemplates, prompts.Prompts)
	}
}

// erring is a transform with one tool, fail, whose call returns err, and
// another, below, whose call passes on the error of the tool add below
// it, wrapped when wrap is set.
type erring struct {
	fastmcp.BaseTransform
	err  error
	wrap bool
}

func (e erring) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	switch name {
	case "fail":
		return fastmcp.Tool{Definition: &mcp.Tool{Name: "fail"}, Call: func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
			return nil, e.err
		}}, true
	case "below":
		add, ok := next(ctx, "add")
		return fastmcp.Tool{Definition: add.Definition, Call: func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
			res, err := add.Call(ctx, req)
			if err != nil && e.wrap {
				return nil, fmt.Errorf("wrapped: %w", err)
			}
			return res, err
		}}, ok
	case "nohandler":
		return fastmcp.Tool{Definition: &mcp.Tool{Name: "nohandler"}}, true
	}
	return next(ctx, name)
}

func TestTransformToolErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		transform erring
		mask      bool
		tool      string
		want      string
	}{
		"its own error is a tool error":        {erring{err: errors.New("boom")}, false, "fail", "Error calling tool 'fail': boom"},
		"masking hides its own error":          {erring{err: errors.New("boom")}, true, "fail", "Error calling tool 'fail'"},
		"masking shows an Errorf":              {erring{err: fastmcp.Errorf("shown")}, true, "fail", "shown"},
		"an error from below passes on":        {erring{}, false, "below", "invalid arguments"},
		"a wrapped error from below passes on": {erring{wrap: true}, false, "below", "wrapped: invalid arguments"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var opts []fastmcp.ServerOption
			if c.mask {
				opts = append(opts, fastmcp.WithMaskErrorDetails())
			}
			s := fastmcp.New("erring", opts...)
			addComponents(s)
			s.AddTransform(c.transform)

			res := callTool(t, connect(t, s), c.tool, map[string]any{"a": "not a number"})

			if !res.IsError || !strings.HasPrefix(textOf(t, res), c.want) {
				t.Fatalf("got %+v, want an error starting %q", res.Content, c.want)
			}
		})
	}
}

func TestATransformsProtocolErrorReachesTheClient(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("erring")
	s.AddTransform(erring{err: &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "refused"}})

	_, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "fail"})

	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Message != "refused" {
		t.Fatalf("got %v", err)
	}
}

func TestAToolWithNoHandlerIsUnknown(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("erring")
	s.AddTransform(erring{})

	_, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "nohandler"})

	if err == nil || !strings.Contains(err.Error(), `unknown tool "nohandler"`) {
		t.Fatalf("got %v", err)
	}
}

func TestServerTransformsSeeOnlyWhatAuthChecksShow(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("guarded")
	fastmcp.AddTool(s, "secret", func(context.Context, struct{}) (string, error) { return "s", nil },
		fastmcp.Authorize(fastmcp.RequireScopes("admin")))
	fastmcp.AddTool(s, "open", func(context.Context, struct{}) (string, error) { return "o", nil })
	s.AddTransform(renaming{})
	cs := connectAs(t, s, "")
	ctx := t.Context()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, callErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "t_secret"})

	if names := toolNames(tools.Tools); !slices.Equal(names, []string{"t_open"}) || callErr == nil {
		t.Fatalf("tools %q, call error %v", names, callErr)
	}
}

func TestAMountedServersTransformsApplyToItsLookups(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	addComponents(child)
	child.AddTransform(renaming{})
	parent := fastmcp.New("parent")
	parent.Mount(child, fastmcp.WithNamespace("ch"))
	cs := connect(t, parent)

	good := textOf(t, callTool(t, cs, "ch_t_add", map[string]int{"a": 3}))
	bad := callTool(t, cs, "ch_t_add", map[string]string{"a": "three"})

	if good != "+++" || !bad.IsError || !strings.HasPrefix(textOf(t, bad), "invalid arguments") {
		t.Fatalf("good %q, bad %+v", good, bad.Content)
	}
}

// skillfulProvider is a provider that is also a skill source with no
// skills.
type skillfulProvider struct{ fixedProvider }

func (skillfulProvider) Skills(context.Context) (map[string]*skills.Skill, error) { return nil, nil }

func TestProviderTransformsKeepTheProvidersLifespanAndSkills(t *testing.T) {
	t.Parallel()
	inner := lifespanProvider{events: make(chan string, 2)}
	s := fastmcp.New("lives")
	s.AddProvider(inner, fastmcp.WithTransforms(renaming{}))
	s.AddProvider(skillfulProvider{fixedProvider{name: "skills", tools: []string{"x"}}}, fastmcp.WithTransforms(renaming{}))
	ctx := t.Context()

	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	tools, err := connect(t, s).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	events := []string{<-inner.events, <-inner.events}
	if !slices.Equal(events, []string{"start", "stop"}) || !slices.Equal(toolNames(tools.Tools), []string{"t_x"}) {
		t.Fatalf("events %q, tools %q", events, toolNames(tools.Tools))
	}
}

func TestNilTransformsPanic(t *testing.T) {
	t.Parallel()
	cases := map[string]func(){
		"AddTransform":   func() { fastmcp.New("nil").AddTransform(nil) },
		"WithTransforms": func() { fastmcp.WithTransforms(nil) },
	}
	for name, add := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			add()
		})
	}
}
