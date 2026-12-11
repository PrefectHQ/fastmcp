package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// internal tags guardedServer's secret components for the visibility
// tests, which disable them in place of checking a scope.
var internal = fastmcp.Tags("internal")

// disabledServer is guardedServer with its secret components tagged
// internal and no auth checks, after disable has run.
func disabledServer(disable func(*fastmcp.Server)) *fastmcp.Server {
	s := fastmcp.New("guarded", withTestStateKey(), quiet(),
		fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
			return &fastmcp.Completion{Values: []string{"any"}}, nil
		}))
	public := fastmcp.Tags("public")
	fastmcp.AddTool(s, "public", hello, public)
	fastmcp.AddTool(s, "secret", hello, internal)
	fastmcp.AddResource(s, "data://public", helloResource, public)
	fastmcp.AddResource(s, "data://secret", helloResource, internal)
	fastmcp.AddResourceTemplate(s, "secret://{id}", helloTemplate, internal)
	fastmcp.AddResourceTemplate(s, "public://{id}", helloTemplate, public)
	fastmcp.AddPrompt(s, "public", helloPrompt, public)
	fastmcp.AddPrompt(s, "secret", helloPrompt, internal)
	disable(s)
	return s
}

// disablings are the ways to disable disabledServer's secret components.
var disablings = map[string]func(*fastmcp.Server){
	"by tag": func(s *fastmcp.Server) { s.Disable(fastmcp.Match{Tags: []string{"internal"}}) },
	"by name and URI": func(s *fastmcp.Server) {
		s.Disable(fastmcp.Match{Names: []string{"secret", "data://secret", "secret://{id}"}})
	},
	"by key": func(s *fastmcp.Server) {
		s.Disable(fastmcp.Match{Keys: []string{"tool:secret@", "resource:data://secret@", "template:secret://{id}@", "prompt:secret@"}})
	},
	"by allowlist": func(s *fastmcp.Server) { s.EnableOnly(fastmcp.Match{Tags: []string{"public"}}) },
	"all, then a tag": func(s *fastmcp.Server) {
		s.Disable(fastmcp.Match{All: true})
		s.Enable(fastmcp.Match{Tags: []string{"public"}})
	},
	"by kind and name": func(s *fastmcp.Server) {
		s.Disable(fastmcp.Match{Names: []string{"secret"}, Components: []string{"tool", "prompt"}})
		s.Disable(fastmcp.Match{Names: []string{"data://secret"}, Components: []string{"resource"}})
		s.Disable(fastmcp.Match{Names: []string{"secret://{id}"}, Components: []string{"template"}})
	},
}

func TestADisabledComponentIsLeftOutOfLists(t *testing.T) {
	t.Parallel()
	want := []string{"tool public", "resource data://public", "template public://{id}", "prompt public"}
	for name, disable := range disablings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := listed(t, connectAs(t, disabledServer(disable), "")); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestADisabledComponentAnswersAsOneThatIsNotServed(t *testing.T) {
	t.Parallel()
	for disabling, disable := range disablings {
		for name, probe := range probes {
			t.Run(disabling+"/"+name, func(t *testing.T) {
				t.Parallel()
				disabled := probe(t.Context(), connectAs(t, disabledServer(disable), ""))
				absent := probe(t.Context(), connectAs(t, publicServer(), ""))
				if disabled != absent || !strings.HasPrefix(disabled, "error: ") {
					t.Fatalf("disabled: %s\nabsent: %s", disabled, absent)
				}
			})
		}
	}
}

func TestEnablingAfterDisablingServesTheComponentAgain(t *testing.T) {
	t.Parallel()
	s := disabledServer(func(s *fastmcp.Server) {
		s.Disable(fastmcp.Match{Tags: []string{"internal"}})
		s.Enable(fastmcp.Match{Names: []string{"secret"}, Components: []string{"tool"}})
	})
	cs := connectAs(t, s, "")

	got := answer(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}}))

	if !strings.HasPrefix(got, "result: ") || slices.Contains(listed(t, cs), "prompt secret") {
		t.Fatalf("got %s, listed %q", got, listed(t, cs))
	}
}

func TestMatchCriteriaNarrowEachOther(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		match fastmcp.Match
		want  bool
	}{
		"name and tag both match":   {fastmcp.Match{Names: []string{"secret"}, Tags: []string{"internal"}}, true},
		"name matches, tag doesn't": {fastmcp.Match{Names: []string{"secret"}, Tags: []string{"other"}}, false},
		"no criteria":               {fastmcp.Match{}, false},
		"empty names":               {fastmcp.Match{Names: []string{}}, false},
		"empty keys":                {fastmcp.Match{Keys: []string{}, Tags: []string{"internal"}}, false},
		"a key without its @":       {fastmcp.Match{Keys: []string{"tool:secret"}}, false},
		"a version on unversioned":  {fastmcp.Match{Version: &fastmcp.VersionSpec{GTE: "0"}}, false},
		"another kind":              {fastmcp.Match{Names: []string{"secret"}, Components: []string{"prompt"}}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := disabledServer(func(s *fastmcp.Server) { s.Disable(c.match) })

			got := !slices.Contains(listed(t, connectAs(t, s, "")), "tool secret")

			if got != c.want {
				t.Fatalf("disabled %v, want %v", got, c.want)
			}
		})
	}
}

func TestMatchRefusesAnUnknownKind(t *testing.T) {
	t.Parallel()
	defer func() {
		if r, _ := recover().(string); !strings.Contains(r, `"tools" is not a kind of component`) {
			t.Fatalf("got %q", r)
		}
	}()

	fastmcp.New("s").Disable(fastmcp.Match{Components: []string{"tools"}})
}

// mountedChild is a child server, mounted on a parent under namespace w,
// with a tool, a fixed resource, a template, and a prompt each tagged
// internal.
func mountedChild() (*fastmcp.Server, *fastmcp.Server) {
	child := fastmcp.New("child", withTestStateKey(), quiet())
	fastmcp.AddTool(child, "secret", hello, internal)
	fastmcp.AddResource(child, "data://secret", helloResource, internal)
	fastmcp.AddResourceTemplate(child, "secret://{id}", helloTemplate, internal)
	fastmcp.AddPrompt(child, "secret", helloPrompt, internal)
	fastmcp.AddTool(child, "open", hello)
	parent := fastmcp.New("parent", withTestStateKey(), quiet())
	parent.Mount(child)
	return parent, child
}

func TestDisablingAppliesToMountedComponents(t *testing.T) {
	t.Parallel()
	for name, onParent := range map[string]bool{"on the parent": true, "on the child": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent, child := mountedChild()
			target := map[bool]*fastmcp.Server{true: parent, false: child}[onParent]
			target.Disable(fastmcp.Match{Tags: []string{"internal"}})
			cs := connectAs(t, parent, "")

			if got := listed(t, cs); !reflect.DeepEqual(got, []string{"tool open"}) {
				t.Fatalf("listed %q", got)
			}
			for probe, run := range probes {
				if got := run(t.Context(), cs); !strings.HasPrefix(got, "error: ") {
					t.Fatalf("%s: %s", probe, got)
				}
			}
		})
	}
}

// providedComponents is a provider that lists a tool, a fixed resource, a
// template, and a prompt, each tagged internal, and answers for them.
type providedComponents struct{ fastmcp.BaseProvider }

var internalMeta = mcp.Meta{"fastmcp": map[string]any{"tags": []any{"internal"}}}

func (providedComponents) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "secret", Meta: internalMeta, InputSchema: map[string]any{"type": "object"}}}, nil
}

func (providedComponents) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: req.Params.Name}}}, true, nil
}

func (providedComponents) ListResources(context.Context) ([]*mcp.Resource, error) {
	return []*mcp.Resource{{URI: "data://secret", Name: "secret", Meta: internalMeta}}, nil
}

func (providedComponents) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return []*mcp.ResourceTemplate{{URITemplate: "broken://{", Name: "broken", Meta: internalMeta}, {URITemplate: "secret://{id}", Name: "secret", Meta: internalMeta}}, nil
}

func (providedComponents) ReadResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "hello"}}}, true, nil
}

func (providedComponents) ListPrompts(context.Context) ([]*mcp.Prompt, error) {
	return []*mcp.Prompt{{Name: "secret", Meta: internalMeta}}, nil
}

func (providedComponents) GetPrompt(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{}}, true, nil
}

func TestDisablingAppliesToProvidersAndToComponentsAddedThroughMCP(t *testing.T) {
	t.Parallel()
	servers := map[string]func() *fastmcp.Server{
		"a provider": func() *fastmcp.Server {
			s := fastmcp.New("provided", withTestStateKey(), quiet())
			s.AddProvider(providedComponents{})
			return s
		},
		"the SDK's registry": func() *fastmcp.Server {
			s := fastmcp.New("direct", withTestStateKey(), quiet())
			s.MCP().AddResource(&mcp.Resource{URI: "data://secret", Name: "secret", Meta: internalMeta}, readHello)
			s.MCP().AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "secret://{id}", Name: "secret", Meta: internalMeta}, readHello)
			return s
		},
	}
	reads := []string{"data://secret", "secret://1"}
	for name, build := range servers {
		for _, uri := range reads {
			t.Run(name+"/"+uri, func(t *testing.T) {
				t.Parallel()
				s := build()
				cs := connectAs(t, s, "")
				before := answer(cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}))

				s.Disable(fastmcp.Match{Tags: []string{"internal"}})
				after := answer(cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}))

				if !strings.HasPrefix(before, "result: ") || !strings.Contains(after, "Resource not found") {
					t.Fatalf("before: %s\nafter: %s", before, after)
				}
			})
		}
	}
}

func readHello(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "hello"}}}, nil
}

func TestDisablingAProvidersToolAndPrompt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("provided", withTestStateKey(), quiet())
	s.AddProvider(providedComponents{})
	s.Disable(fastmcp.Match{Tags: []string{"internal"}})
	cs := connectAs(t, s, "")

	call := answer(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}}))
	get := answer(cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "secret"}))

	if !strings.Contains(call, `unknown tool "secret"`) || !strings.Contains(get, `unknown prompt "secret"`) || len(listed(t, cs)) != 0 {
		t.Fatalf("call: %s\nget: %s\nlisted: %q", call, get, listed(t, cs))
	}
}

func TestAComponentNoListShowsIsJudgedByItsName(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("provided", withTestStateKey(), quiet())
	s.AddProvider(unlisted{})
	s.Disable(fastmcp.Match{Names: []string{"ghost", "data://ghost"}})
	cs := connectAs(t, s, "")

	call := answer(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "ghost", Arguments: map[string]any{}}))
	get := answer(cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "ghost"}))
	read := answer(cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "data://ghost"}))
	other := answer(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "other", Arguments: map[string]any{}}))

	if !strings.HasPrefix(call, "error: ") || !strings.HasPrefix(get, "error: ") || !strings.HasPrefix(read, "error: ") || !strings.HasPrefix(other, "result: ") {
		t.Fatalf("call: %s\nget: %s\nread: %s\nother: %s", call, get, read, other)
	}
}

// unlisted is a provider that lists nothing and answers every request.
type unlisted struct{ providedComponents }

func (unlisted) ListTools(context.Context) ([]*mcp.Tool, error) { return nil, nil }

func (unlisted) ListResources(context.Context) ([]*mcp.Resource, error) { return nil, nil }

func (unlisted) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return nil, nil
}

func (unlisted) ListPrompts(context.Context) ([]*mcp.Prompt, error) { return nil, nil }

func TestAHiddenToolIgnoresItsParamHeaders(t *testing.T) {
	t.Parallel()
	servers := map[string]func(*fastmcp.Server){
		"disabled": func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil })
			s.Disable(fastmcp.Match{Names: []string{"deploy"}})
		},
		"denied by its checks": func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil }, needsAdmin)
		},
		"absent": func(*fastmcp.Server) {},
	}
	answers := map[string]string{}
	for name, build := range servers {
		s := fastmcp.New("web", withTestStateKey(), quiet())
		build(s)
		web := httptest.NewServer(s.Handler())
		t.Cleanup(web.Close)
		status, body := callWithHeaders(t, web.URL, http.Header{"Mcp-Param-Region": {"eu-west1"}})
		answers[name] = strings.Join([]string{http.StatusText(status), body}, " ")
	}

	if answers["disabled"] != answers["absent"] || answers["denied by its checks"] != answers["absent"] {
		t.Fatalf("%q", answers)
	}
}

func TestAToolEnabledAfterItsHeadersWereScreenedStillChecksThem(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil })
	s.Disable(fastmcp.Match{Names: []string{"deploy"}})
	// The tool is enabled again once the endpoint has screened the
	// headers, and before the call reaches the routing.
	s.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				s.Enable(fastmcp.Match{Names: []string{"deploy"}})
			}
			return next(ctx, method, req)
		}
	})
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)

	mismatched, refusal := callWithHeaders(t, web.URL, http.Header{"Mcp-Param-Region": {"eu-west1"}})
	s.Disable(fastmcp.Match{Names: []string{"deploy"}})
	matching, _ := callWithHeaders(t, web.URL, http.Header{"Mcp-Param-Region": {"us-west1"}})

	if mismatched != http.StatusBadRequest || !strings.Contains(refusal, "-32020") || matching != http.StatusOK {
		t.Fatalf("%d %s, then %d", mismatched, refusal, matching)
	}
}

func TestUpdatesOfADisabledResourceDoNotReachSubscribers(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("subscribe", quiet(), withTestStateKey())
	fastmcp.AddResource(s, "data://public", helloResource)
	fastmcp.AddResource(s, "data://secret", helloResource, internal)
	s.AddProvider(providedComponents{})
	sent := sentUpdates(s)
	subscribeAs(t, s, "read", "data://secret", "data://public", "secret://1")
	s.Disable(fastmcp.Match{Tags: []string{"internal"}})

	for _, uri := range []string{"data://secret", "data://public", "secret://1"} {
		if err := s.NotifyResourceUpdated(t.Context(), uri); err != nil {
			t.Fatal(err)
		}
	}

	if got := sent(); !slices.Equal(got, []string{"data://public"}) {
		t.Fatalf("sent %q", got)
	}
}

func TestInProcessRequestsDoNotReachADisabledComponent(t *testing.T) {
	t.Parallel()
	s := disabledServer(disablings["by tag"])
	fastmcp.AddTool(s, "relay", func(ctx context.Context, _ struct{}) (string, error) {
		tools, _ := fastmcp.ListTools(ctx)
		_, readErr := fastmcp.ReadResource(ctx, "data://secret")
		_, getErr := fastmcp.GetPrompt(ctx, "secret", map[string]string{"topic": "x"})
		return fmt.Sprint(len(tools), errors.Is(readErr, fastmcp.ErrNotFound), errors.Is(getErr, fastmcp.ErrNotFound)), nil
	})
	cs := connectAs(t, s, "")

	got := answer(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "relay", Arguments: map[string]any{}}))

	if !strings.Contains(got, `"text":"2 true true"`) {
		t.Fatal(got)
	}
}

func TestTheManifestLeavesOutDisabledComponents(t *testing.T) {
	t.Parallel()
	manifest, err := disabledServer(disablings["by tag"]).Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(manifest), "secret") {
		t.Fatalf("%s", manifest)
	}
}

func TestDisablingTellsListenersTheListsChanged(t *testing.T) {
	t.Parallel()
	s := disabledServer(func(*fastmcp.Server) {})
	_, changed := listening(t, s)

	s.Disable(fastmcp.Match{Names: []string{"secret"}, Components: []string{"tool"}})

	if got := <-changed; got != "tools" {
		t.Fatalf("got %q", got)
	}
}
