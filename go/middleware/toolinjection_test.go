package middleware_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

type greetIn struct {
	Name string `json:"name" jsonschema:"who to greet"`
	Loud bool   `json:"loud,omitempty"`
}

// greeter returns an injected tool named name that says hello.
func greeter(name, greeting string) middleware.InjectedTool {
	return middleware.NewInjectedTool(name, "Greets someone.", func(_ context.Context, in greetIn) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text(greeting + " " + in.Name)}}, nil
	})
}

func toolNames(tools []*mcp.Tool) []string {
	var names []string
	for _, t := range tools {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	return names
}

func TestToolInjectionListsAndCallsInjectedTools(t *testing.T) {
	t.Parallel()
	c := connect(t, nil, middleware.NewToolInjectionMiddleware(greeter("greet", "hello")))

	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.CallTool(t.Context(), "greet", map[string]any{"name": "Ann"})

	if !slices.Contains(toolNames(tools), "greet") {
		t.Errorf("tools = %v, want greet listed", toolNames(tools))
	}
	if err != nil || firstText(res) != "hello Ann" {
		t.Errorf("got %v, %v", res, err)
	}
	for _, tool := range tools {
		if tool.Name == "greet" && (tool.Description != "Greets someone." || tool.InputSchema == nil) {
			t.Errorf("the injected tool is %+v, want its description and schema", tool)
		}
	}
}

func TestToolInjectionLeavesOtherToolsToTheServer(t *testing.T) {
	t.Parallel()
	c := connect(t, nil, middleware.NewToolInjectionMiddleware(greeter("greet", "hello")))

	res, err := c.CallTool(t.Context(), "echo", map[string]any{"text": "hi"})

	if err != nil || firstText(res) != "echo hi" {
		t.Errorf("got %v, %v", res, err)
	}
}

func TestToolInjectionReplacesARegisteredToolOfTheSameName(t *testing.T) {
	t.Parallel()
	c := connect(t, nil, middleware.NewToolInjectionMiddleware(greeter("echo", "injected")))

	tools, _ := c.ListTools(t.Context())
	res, err := c.CallTool(t.Context(), "echo", map[string]any{"name": "Ann"})

	if n := len(slices.DeleteFunc(toolNames(tools), func(n string) bool { return n != "echo" })); n != 1 {
		t.Errorf("echo is listed %d times, want once", n)
	}
	if err != nil || firstText(res) != "injected Ann" {
		t.Errorf("got %v, %v", res, err)
	}
}

func TestToolInjectionPrefersTheMiddlewareAddedFirst(t *testing.T) {
	t.Parallel()
	c := connect(t, nil,
		middleware.NewToolInjectionMiddleware(greeter("greet", "first")),
		middleware.NewToolInjectionMiddleware(greeter("greet", "second")))

	tools, _ := c.ListTools(t.Context())
	res, _ := c.CallTool(t.Context(), "greet", map[string]any{"name": "Ann"})

	if got := firstText(res); got != "first Ann" {
		t.Errorf("call = %q, want the first middleware's tool", got)
	}
	if n := len(slices.DeleteFunc(toolNames(tools), func(n string) bool { return n != "greet" })); n != 1 {
		t.Errorf("greet is listed %d times, want once", n)
	}
}

func TestToolInjectionKeepsTheLastToolOfADuplicateName(t *testing.T) {
	t.Parallel()
	m := middleware.NewToolInjectionMiddleware(greeter("greet", "one"), greeter("other", "x"), greeter("greet", "two"))

	tool, ok := m.Tool("greet")

	names := toolNames(m.Tools())
	if !ok || tool.Name != "greet" || len(names) != 2 {
		t.Errorf("tools = %v, found = %v", names, ok)
	}
	res, _ := m.OnCallTool(t.Context(), request("greet", `{"name":"Ann"}`), nil)
	if got := firstText(res); got != "two Ann" {
		t.Errorf("call = %q, want the last tool", got)
	}
}

func TestToolInjectionFindsOnlyInjectedTools(t *testing.T) {
	t.Parallel()
	m := middleware.NewToolInjectionMiddleware(greeter("greet", "hello"))

	if _, ok := m.Tool("echo"); ok {
		t.Error("found a tool that was not injected")
	}
}

func TestToolInjectionDoesNotChangeTheListItGets(t *testing.T) {
	t.Parallel()
	m := middleware.NewToolInjectionMiddleware(greeter("greet", "hello"))
	shared := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "echo"}, {Name: "greet"}}, NextCursor: "c"}

	res, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return shared, nil
	})

	if err != nil || len(res.Tools) != 2 || res.Tools[0].Name != "echo" || res.Tools[1] == shared.Tools[1] || res.NextCursor != "c" {
		t.Errorf("got %+v, %v", res, err)
	}
	if len(shared.Tools) != 2 || shared.Tools[1].Name != "greet" || shared.Tools[1].Description != "" {
		t.Error("the shared list was changed")
	}
}

func TestToolInjectionPassesAListErrorOn(t *testing.T) {
	t.Parallel()
	m := middleware.NewToolInjectionMiddleware(greeter("greet", "hello"))

	_, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return nil, errSecret
	})

	if !errors.Is(err, errSecret) {
		t.Errorf("got %v", err)
	}
}

func TestInjectedToolsValidateTheirArguments(t *testing.T) {
	t.Parallel()
	c := connect(t, nil, middleware.NewToolInjectionMiddleware(greeter("greet", "hello")))

	_, err := c.CallTool(t.Context(), "greet", map[string]any{"name": 5})

	if err == nil || err.Error() != `invalid arguments: "name" must be a string, not an integer` {
		t.Errorf("got %v, want a tool error that names the argument", err)
	}
}

func TestInjectedToolsRefuseArgumentsThatDoNotDecode(t *testing.T) {
	t.Parallel()
	m := middleware.NewToolInjectionMiddleware(greeter("greet", "hello"))

	_, err := m.OnCallTool(t.Context(), request("greet", `[1]`), nil)

	if _, ok := errors.AsType[*fastmcp.Error](err); !ok {
		t.Errorf("got %v, want an *fastmcp.Error", err)
	}
}

func TestInjectedToolErrorsReachTheClient(t *testing.T) {
	t.Parallel()
	failing := middleware.NewInjectedTool("fail", "Fails.", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return nil, fastmcp.Errorf("no such customer")
	})
	c := connect(t, nil, middleware.NewToolInjectionMiddleware(failing))

	_, err := c.CallTool(t.Context(), "fail", nil)

	if err == nil || err.Error() != "no such customer" {
		t.Errorf("got %v, want the message written for the caller", err)
	}
}

func TestInjectedToolsHideOtherErrorsWhenTheServerMasks(t *testing.T) {
	t.Parallel()
	failing := middleware.NewInjectedTool("fail", "Fails.", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return nil, errSecret
	})
	c := connect(t, []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, middleware.NewToolInjectionMiddleware(failing))

	_, err := c.CallTool(t.Context(), "fail", nil)

	var rpc *jsonrpc.Error
	if !errors.As(err, &rpc) || rpc.Message != "Internal server error" {
		t.Errorf("got %v, want the masked internal error", err)
	}
}

func TestNewToolInjectionMiddlewarePanicsOnAnIncompleteTool(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("did not panic")
		}
	}()
	middleware.NewToolInjectionMiddleware(middleware.InjectedTool{})
}

func TestNewInjectedToolPanicsWhenNoSchemaCanBeBuilt(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("did not panic")
		}
	}()
	middleware.NewInjectedTool("bad", "", func(context.Context, chan int) (*fastmcp.ToolResult, error) { return nil, nil })
}
