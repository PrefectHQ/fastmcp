package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// hiddenToolMiddleware leaves every tool named "hidden" out of tools/list.
type hiddenToolMiddleware struct{ fastmcp.BaseMiddleware }

func (hiddenToolMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	kept := *res
	kept.Tools = slices.DeleteFunc(slices.Clone(res.Tools), func(t *mcp.Tool) bool { return t.Name == "hidden" })
	return &kept, nil
}

// peerProvider serves a resource and a prompt that the server does not.
type peerProvider struct{ fastmcp.BaseProvider }

func (peerProvider) ListResources(context.Context) ([]*mcp.Resource, error) {
	return []*mcp.Resource{{URI: "remote://doc", Name: "doc"}}, nil
}

func (peerProvider) ReadResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	if req.Params.URI != "remote://doc" {
		return nil, false, nil
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "remote://doc", Text: "from the provider"}}}, true, nil
}

func (peerProvider) ListPrompts(context.Context) ([]*mcp.Prompt, error) {
	return []*mcp.Prompt{{Name: "remote-greet"}}, nil
}

func (peerProvider) GetPrompt(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	if req.Params.Name != "remote-greet" {
		return nil, false, nil
	}
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: fastmcp.Text("hello from afar")}}}, true, nil
}

func (peerProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "far", InputSchema: &jsonschema.Schema{Type: "object"}}}, nil
}

func (peerProvider) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return []*mcp.ResourceTemplate{{Name: "far", URITemplate: "far://{id}"}}, nil
}

// inProcessServer has a tool, probe, that runs fn in a request.
func inProcessServer(fn func(context.Context) (string, error)) *fastmcp.Server {
	s := fastmcp.New("inprocess", withTestStateKey(), quiet(), fastmcp.WithMiddleware(hiddenToolMiddleware{}))
	s.AddProvider(peerProvider{})
	fastmcp.AddTool(s, "visible", func(context.Context, struct{}) (string, error) { return "", nil })
	fastmcp.AddTool(s, "hidden", func(context.Context, struct{}) (string, error) { return "", nil })
	fastmcp.AddResource(s, "app://config", func(context.Context) (string, error) { return "debug=true", nil })
	fastmcp.AddResourceTemplate(s, "app://user/{name}", func(_ context.Context, p struct {
		Name string `json:"name"`
	},
	) (string, error) {
		return "user " + p.Name, nil
	})
	fastmcp.AddPrompt(s, "greet", func(_ context.Context, a struct {
		Who string `json:"who"`
	},
	) (string, error) {
		return "Hello, " + a.Who, nil
	})
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) { return fn(ctx) })
	return s
}

// probe runs fn inside a request to a server and returns its answer.
func probe(t *testing.T, fn func(context.Context) (string, error)) string {
	t.Helper()
	res, err := connect(t, inProcessServer(fn)).CallTool(t.Context(), &mcp.CallToolParams{Name: "probe"})
	if err != nil || res.IsError {
		t.Fatalf("probe failed: %v %+v", err, res)
	}
	return textOf(t, res)
}

func TestListToolsReturnsWhatTheMiddlewareLetsAClientSee(t *testing.T) {
	t.Parallel()
	got := probe(t, func(ctx context.Context) (string, error) {
		tools, err := fastmcp.ListTools(ctx)
		names := []string{}
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		return strings.Join(names, ","), err
	})

	if got != "far,probe,visible" {
		t.Fatalf("got %q", got)
	}
}

func TestListsIncludeTheProvidersComponents(t *testing.T) {
	t.Parallel()
	got := probe(t, func(ctx context.Context) (string, error) {
		resources, err := fastmcp.ListResources(ctx)
		if err != nil {
			return "", err
		}
		templates, err := fastmcp.ListResourceTemplates(ctx)
		if err != nil {
			return "", err
		}
		prompts, err := fastmcp.ListPrompts(ctx)
		return fmt.Sprint(len(resources), len(templates), len(prompts)), err
	})

	if got != "2 2 2" {
		t.Fatalf("resources, templates, prompts: %q", got)
	}
}

func TestReadResourceReadsFromTheServerAndItsProviders(t *testing.T) {
	t.Parallel()
	for uri, want := range map[string]string{
		"app://config":    "debug=true",
		"app://user/ada":  "user ada",
		"remote://doc":    "from the provider",
		"app://user/ada?": "user ada",
	} {
		t.Run(uri, func(t *testing.T) {
			t.Parallel()
			got := probe(t, func(ctx context.Context) (string, error) {
				res, err := fastmcp.ReadResource(ctx, uri)
				if err != nil {
					return "", err
				}
				return res.Contents[0].Text, nil
			})

			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestGetPromptRendersFromTheServerAndItsProviders(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"greet": "Hello, Ada", "remote-greet": "hello from afar"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := probe(t, func(ctx context.Context) (string, error) {
				res, err := fastmcp.GetPrompt(ctx, name, map[string]string{"who": "Ada"})
				if err != nil {
					return "", err
				}
				text, _ := res.Messages[0].Content.(*mcp.TextContent)
				return text.Text, nil
			})

			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestMissingComponentsAreErrNotFound(t *testing.T) {
	t.Parallel()
	got := probe(t, func(ctx context.Context) (string, error) {
		_, readErr := fastmcp.ReadResource(ctx, "nowhere://x")
		_, promptErr := fastmcp.GetPrompt(ctx, "nothing", nil)
		return fmt.Sprint(errors.Is(readErr, fastmcp.ErrNotFound), errors.Is(promptErr, fastmcp.ErrNotFound)), nil
	})

	if got != "true true" {
		t.Fatalf("got %q", got)
	}
}

func TestInProcessCallsOutsideARequestReturnErrNoRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, toolsErr := fastmcp.ListTools(ctx)
	_, resourcesErr := fastmcp.ListResources(ctx)
	_, templatesErr := fastmcp.ListResourceTemplates(ctx)
	_, promptsErr := fastmcp.ListPrompts(ctx)
	_, readErr := fastmcp.ReadResource(ctx, "app://config")
	_, getErr := fastmcp.GetPrompt(ctx, "greet", nil)

	for name, err := range map[string]error{
		"tools": toolsErr, "resources": resourcesErr, "templates": templatesErr, "prompts": promptsErr, "read": readErr, "get": getErr,
	} {
		if !errors.Is(err, fastmcp.ErrNoRequest) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// A handler's own failure comes back as the error it returned.
func TestReadResourceReturnsTheHandlersError(t *testing.T) {
	t.Parallel()
	s := inProcessServer(func(ctx context.Context) (string, error) {
		_, err := fastmcp.ReadResource(ctx, "app://broken")
		return fmt.Sprint(err), nil
	})
	fastmcp.AddResource(s, "app://broken", func(context.Context) (string, error) { return "", errors.New("disk on fire") })

	res, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "probe"})

	if got := textOf(t, res); err != nil || !strings.Contains(got, "disk on fire") {
		t.Fatalf("got %q, %v", got, err)
	}
}

// innerAskingServer returns a server whose tool probe returns what call
// returns, and a resource, a prompt, and a tool that each ask the client
// for a name.
func innerAskingServer(call func(context.Context) (string, error)) *fastmcp.Server {
	s := inProcessServer(call)
	ask := func(ctx context.Context) (string, error) {
		answer, err := fastmcp.ElicitValue[string](ctx, "q", "Name?")
		return "hello " + answer.Value, err
	}
	fastmcp.AddResource(s, "app://asks", ask)
	fastmcp.AddPrompt(s, "asks", func(ctx context.Context, _ struct{}) (string, error) { return ask(ctx) })
	fastmcp.AddTool(s, "asks", func(ctx context.Context, _ struct{}) (string, error) { return ask(ctx) })
	return s
}

func TestInProcessCallsPassInputRequestsOnToTheClient(t *testing.T) {
	t.Parallel()
	cases := map[string]func(context.Context) (string, error){
		"a resource": func(ctx context.Context) (string, error) {
			res, err := fastmcp.ReadResource(ctx, "app://asks")
			if err != nil {
				return "", err
			}
			return res.Contents[0].Text, nil
		},
		"a prompt": func(ctx context.Context) (string, error) {
			res, err := fastmcp.GetPrompt(ctx, "asks", nil)
			if err != nil {
				return "", err
			}
			text, _ := res.Messages[0].Content.(*mcp.TextContent)
			return text.Text, nil
		},
		"a tool": func(ctx context.Context) (string, error) {
			res, err := fastmcp.CallTool(ctx, "asks", nil)
			if err != nil {
				return "", err
			}
			text, _ := res.Content[0].(*mcp.TextContent)
			return text.Text, nil
		},
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "Ada"}}, nil
			}
			c := fastmcptest.Connect(t, innerAskingServer(call), client.WithElicitationHandler(answer))

			got, err := client.CallToolAs[string](t.Context(), c, "probe", nil)

			if err != nil || got != "hello Ada" {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

// wrongResultMiddleware answers every tools/list with a prompts list.
type wrongResultMiddleware struct{ fastmcp.BaseMiddleware }

func (wrongResultMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "tools/list" {
		return &mcp.ListPromptsResult{}, nil
	}
	return next(ctx, method, req)
}

func TestAMiddlewareResultOfTheWrongTypeIsAnError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("wrong", quiet(), fastmcp.WithMiddleware(wrongResultMiddleware{}))
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
		_, err := fastmcp.ListTools(ctx)
		return fmt.Sprint(err), nil
	})

	res, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "probe"})

	if got := textOf(t, res); err != nil || !strings.Contains(got, "tools/list returned a *mcp.ListPromptsResult, not a *mcp.ListToolsResult") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestAResourceThatReadsItselfReturnsAnError(t *testing.T) {
	t.Parallel()
	s := inProcessServer(func(ctx context.Context) (string, error) {
		_, err := fastmcp.ReadResource(ctx, "app://loop")
		return fmt.Sprint(err), nil
	})
	fastmcp.AddResource(s, "app://loop", func(ctx context.Context) (string, error) {
		res, err := fastmcp.ReadResource(ctx, "app://loop")
		if err != nil {
			return "", err
		}
		return res.Contents[0].Text, nil
	})

	res, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "probe"})

	if got := textOf(t, res); err != nil || !strings.Contains(got, "calls nest too deeply") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestInProcessCallsAreRefusedAfterShutdown(t *testing.T) {
	t.Parallel()
	ctxs := make(chan context.Context, 1)
	s := inProcessServer(func(ctx context.Context) (string, error) {
		ctxs <- fastmcp.Detach(context.WithoutCancel(ctx), fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})
		return "", nil
	})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, _ = connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "probe"})
	detachedCtx := <-ctxs
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	_, err := fastmcp.ReadResource(detachedCtx, "app://config")

	if !errors.Is(err, fastmcp.ErrShutdown) {
		t.Fatalf("got %v", err)
	}
}
