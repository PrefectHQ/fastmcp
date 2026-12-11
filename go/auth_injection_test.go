package fastmcp_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// injector is middleware that serves the tool "magic" itself, as
// ToolInjectionMiddleware does, and follows the contract that
// fastmcp.ToolInjector describes. checks are the tool's own.
type injector struct {
	fastmcp.BaseMiddleware
	tool   *mcp.Tool
	checks []fastmcp.AuthCheck
}

func newInjector(name string, checks ...fastmcp.AuthCheck) injector {
	return injector{tool: &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, checks: checks}
}

func (m injector) InjectedTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	if name != m.tool.Name {
		return nil, false
	}
	hidden, _ := fastmcp.CheckToolAccess(ctx, m.tool, m.checks...)
	return m.tool, !hidden
}

func (m injector) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	// A tool the caller may not see or use is left out of the list.
	if hidden, refusal := fastmcp.CheckToolAccess(ctx, m.tool, m.checks...); hidden || refusal != nil {
		return res, nil //nolint:nilerr // a refusal hides the tool; the list itself succeeded
	}
	out := *res
	out.Tools = []*mcp.Tool{m.tool}
	for _, t := range res.Tools {
		if t.Name != m.tool.Name {
			out.Tools = append(out.Tools, t)
		}
	}
	return &out, nil
}

func (m injector) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if req.Params.Name != m.tool.Name {
		return next(ctx, req)
	}
	hidden, err := fastmcp.CheckToolAccess(ctx, m.tool, m.checks...)
	if hidden {
		return next(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "injected"}}}, nil
}

// injectedServer serves the tool "tagged", tagged admin, behind
// middleware, which may inject tools of the same or other names.
func injectedServer(middleware ...fastmcp.Middleware) *fastmcp.Server {
	s := fastmcp.New("injected", withTestStateKey(), quiet(), fastmcp.WithMiddleware(middleware...))
	fastmcp.AddTool(s, "tagged", hello, fastmcp.Tags("admin"))
	return s
}

func TestAuthMiddlewareChecksInjectedTools(t *testing.T) {
	t.Parallel()
	auth := fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api"))
	refused := "tool error: Authorization failed for tool 'magic': insufficient scope (required: api)"
	cases := map[string]struct {
		middleware []fastmcp.Middleware
		token      string
		want       []string
	}{
		"auth outside, no scope":  {[]fastmcp.Middleware{auth, newInjector("magic")}, "read", []string{refused}},
		"auth outside, the scope": {[]fastmcp.Middleware{auth, newInjector("magic")}, "api", []string{"tool magic", "tool tagged", "injected"}},
		"auth inside, no scope":   {[]fastmcp.Middleware{newInjector("magic"), auth}, "read", []string{refused}},
		"auth inside, the scope":  {[]fastmcp.Middleware{newInjector("magic"), auth}, "api", []string{"tool magic", "tool tagged", "injected"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connectAs(t, injectedServer(c.middleware...), c.token)
			got := append(listed(t, cs), callOutcome(t, cs, "magic"))
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAnInjectedToolsOwnChecksHideIt(t *testing.T) {
	t.Parallel()
	adminScope := fastmcp.RequireScopes("admin")
	unknown := callOutcome(t, connectAs(t, injectedServer(), "read"), "magic")
	cases := map[string]struct {
		token string
		want  []string
	}{
		"another scope": {"read", []string{"tool tagged", unknown}},
		"the scope":     {"admin", []string{"tool magic", "tool tagged", "injected"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connectAs(t, injectedServer(newInjector("magic", adminScope)), c.token)
			got := append(listed(t, cs), callOutcome(t, cs, "magic"))
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// TestAHiddenInjectedToolDoesNotLetACallPastAuthMiddleware injects a tool
// that hides itself under the name of a registered tool that
// AuthMiddleware denies: the call reaches the registered tool, so
// AuthMiddleware must check that one.
func TestAHiddenInjectedToolDoesNotLetACallPastAuthMiddleware(t *testing.T) {
	t.Parallel()
	s := injectedServer(
		fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin")),
		newInjector("tagged", fastmcp.RequireScopes("never")),
	)

	got := callOutcome(t, connectAs(t, s, "read"), "tagged")

	if want := "tool error: Authorization failed for tool 'tagged': insufficient scope (required: admin)"; got != want {
		t.Fatalf("got %q", got)
	}
}

func TestCheckToolAccessOutsideAServerAppliesTheToolsOwnChecks(t *testing.T) {
	t.Parallel()
	tool := &mcp.Tool{Name: "magic"}
	cases := map[string]struct {
		checks []fastmcp.AuthCheck
		hidden bool
	}{
		"no checks":      {nil, false},
		"a check denies": {[]fastmcp.AuthCheck{fastmcp.RequireScopes("admin")}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hidden, err := fastmcp.CheckToolAccess(t.Context(), tool, c.checks...)
			if hidden != c.hidden || err != nil {
				t.Fatalf("got %v, %v", hidden, err)
			}
		})
	}
}

func TestInjectedToolsPassEveryCheckOverStdio(t *testing.T) {
	t.Parallel()
	s := injectedServer(fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api")),
		newInjector("magic", fastmcp.RequireScopes("admin")))
	c := fastmcptest.Transports()[1].Connect(t, s) // stdio

	got, err := client.CallToolAs[string](t.Context(), c, "magic", nil)

	if err != nil || got != "injected" {
		t.Fatalf("got %q, %v", got, err)
	}
}
