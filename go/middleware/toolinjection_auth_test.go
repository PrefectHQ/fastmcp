package middleware_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

var _ fastmcp.ToolInjector = (*middleware.ToolInjectionMiddleware)(nil)

// connectWithScopes connects to s over HTTP with a token that grants scopes.
func connectWithScopes(t *testing.T, s *fastmcp.Server, scopes ...string) *client.Client {
	t.Helper()
	// The server needs a verifier, which cannot be added after New.
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(web.Client()), client.WithBearerToken(scopeToken(scopes))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// scopeToken returns the token that grants scopes in authServer.
func scopeToken(scopes []string) string {
	if slices.Contains(scopes, "api") {
		return "api"
	}
	return "read"
}

// authServer returns a server with a verifier that knows a token with the
// api scope and one with only read, a tagged tool, and middleware.
func authServer(middleware ...fastmcp.Middleware) *fastmcp.Server {
	s := newServer([]fastmcp.ServerOption{fastmcp.WithAuth(&auth.StaticTokenVerifier{
		Tokens: map[string]auth.StaticToken{
			"api":  {ClientID: "a", Scopes: []string{"api"}},
			"read": {ClientID: "r", Scopes: []string{"read"}},
		},
	})}, middleware...)
	fastmcp.AddTool(s, "tagged", func(context.Context, struct{}) (string, error) { return "registered", nil }, fastmcp.Tags("admin"))
	return s
}

// magic returns an injected tool named name that checks, if any are given.
func magic(name string, checks ...fastmcp.AuthCheck) middleware.InjectedTool {
	tool := middleware.NewInjectedTool(name, "m", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("injected")}}, nil
	})
	tool.Auth = checks
	return tool
}

// outcome lists the tools the client sees, and then what a call of name
// gives.
func outcome(t *testing.T, c *client.Client, name string) ([]string, string) {
	t.Helper()
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.CallTool(t.Context(), name, nil)
	if err != nil {
		return toolNames(tools), "error: " + err.Error()
	}
	return toolNames(tools), firstText(res)
}

func TestAuthMiddlewareChecksInjectedToolsWhereverItSits(t *testing.T) {
	t.Parallel()
	require := fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api"))
	refused := "error: Authorization failed for tool 'magic': insufficient scope (required: api)"
	tests := []struct {
		name      string
		before    bool
		scope     string
		wantTools []string
		wantCall  string
	}{
		{"auth before, authorized", true, "api", []string{"echo", "leaky", "magic", "polite", "structured", "tagged", "text"}, "injected"},
		{"auth before, unauthorized", true, "read", nil, refused},
		{"auth after, authorized", false, "api", []string{"echo", "leaky", "magic", "polite", "structured", "tagged", "text"}, "injected"},
		{"auth after, unauthorized", false, "read", nil, refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			injector := middleware.NewToolInjectionMiddleware(magic("magic"))
			order := []fastmcp.Middleware{injector, require}
			if tt.before {
				order = []fastmcp.Middleware{require, injector}
			}
			c := connectWithScopes(t, authServer(order...), tt.scope)

			tools, call := outcome(t, c, "magic")

			if call != tt.wantCall || (tt.wantTools != nil && !slices.Equal(tools, tt.wantTools)) || (tt.wantTools == nil && slices.Contains(tools, "magic")) {
				t.Errorf("tools = %v, call = %q, want tools %v and %q", tools, call, tt.wantTools, tt.wantCall)
			}
		})
	}
}

func TestInjectedToolsOwnChecksHideItLikeAnyOtherTool(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		scope string
		want  bool
	}{
		{"allowed", "api", true},
		{"hidden", "read", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			injector := middleware.NewToolInjectionMiddleware(magic("magic", fastmcp.RequireScopes("api")))
			c := connectWithScopes(t, authServer(injector), tt.scope)

			tools, call := outcome(t, c, "magic")

			if listed := slices.Contains(tools, "magic"); listed != tt.want {
				t.Errorf("listed = %v, want %v", listed, tt.want)
			}
			if called := call == "injected"; called != tt.want {
				t.Errorf("call = %q, want it answered = %v", call, tt.want)
			}
		})
	}
}

func TestAHiddenInjectedToolLeavesTheRegisteredToolItShadows(t *testing.T) {
	t.Parallel()
	injector := middleware.NewToolInjectionMiddleware(magic("tagged", fastmcp.RequireScopes("api")))
	c := connectWithScopes(t, authServer(injector), "read")

	tools, call := outcome(t, c, "tagged")

	if !slices.Contains(tools, "tagged") || call != "registered" {
		t.Errorf("tools = %v, call = %q, want the registered tool listed and called", tools, call)
	}
}

func TestARefusedInjectedToolReplacesTheRegisteredToolItShadows(t *testing.T) {
	t.Parallel()
	restrict := fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "api"))
	shadow := magic("tagged")
	shadow.Tool = &mcp.Tool{Name: "tagged", InputSchema: shadow.Tool.InputSchema, Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []any{"admin"}}}}
	injector := middleware.NewToolInjectionMiddleware(shadow)
	c := connectWithScopes(t, authServer(injector, restrict), "read")

	tools, call := outcome(t, c, "tagged")

	if slices.Contains(tools, "tagged") || call == "injected" || call == "registered" {
		t.Errorf("tools = %v, call = %q, want the refusal and no tool listed", tools, call)
	}
}

func TestInjectedToolFindsTheToolItServes(t *testing.T) {
	t.Parallel()
	injector := middleware.NewToolInjectionMiddleware(magic("magic"))

	tool, found := injector.InjectedTool(t.Context(), "magic")
	other, foundOther := injector.InjectedTool(t.Context(), "other")

	if !found || tool.Name != "magic" || foundOther || other != nil {
		t.Errorf("got %v, %v and %v, %v", tool, found, other, foundOther)
	}
}
