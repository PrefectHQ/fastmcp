package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
)

// staffTokens verifies two tokens: reader-token grants notes:read, and
// admin-token grants notes:read and notes:admin.
func staffTokens() *auth.StaticTokenVerifier {
	return &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"reader-token": {ClientID: "reader", Scopes: []string{"notes:read"}},
		"admin-token":  {ClientID: "admin", Scopes: []string{"notes:read", "notes:admin"}},
	}}
}

// dialAs connects to the server at url as the caller with token.
func dialAs(url, token string) *client.Client {
	httpClient := &http.Client{Transport: bearer(token)}
	c, err := client.Connect(context.Background(), client.HTTP(url, client.WithHTTPClient(httpClient)))
	if err != nil {
		log.Fatal(err)
	}
	return c
}

// visibleTools returns the names of the tools c lists.
func visibleTools(ctx context.Context, c *client.Client) []string {
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func searchNotesTool(context.Context, struct{}) (string, error) { return "3 notes", nil }

func purgeNotesTool(context.Context, struct{}) (string, error) { return "purged", nil }

func ExampleAuthorize() {
	s := fastmcp.New("notes", fastmcp.WithAuth(staffTokens()))
	fastmcp.AddTool(s, "search_notes", searchNotesTool)
	fastmcp.AddTool(s, "purge_notes", purgeNotesTool,
		fastmcp.Authorize(fastmcp.RequireScopes("notes:admin")))
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	for _, token := range []string{"reader-token", "admin-token"} {
		c := dialAs(web.URL, token)
		fmt.Println(token, visibleTools(ctx, c))
		_ = c.Close()
	}
	// Output:
	// reader-token [search_notes]
	// admin-token [purge_notes search_notes]
}

func ExampleAuthOption() {
	adminOnly := fastmcp.Authorize(fastmcp.RequireScopes("notes:admin"))

	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "purge_notes", purgeNotesTool, adminOnly)
	fastmcp.AddResource(s, "notes://audit-log", func(context.Context) (string, error) {
		return "", nil
	}, adminOnly)

	// In memory there is no token, so neither is listed.
	ctx := context.Background()
	c := inMemory(s)
	resources, err := c.ListResources(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(visibleTools(ctx, c), len(resources))
	_ = c.Close()
	// Output: [] 0
}

func ExampleNewAuthMiddleware() {
	s := fastmcp.New("notes", fastmcp.WithAuth(staffTokens()),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(
			fastmcp.RestrictTag("admin", "notes:admin"),
		)))
	fastmcp.AddTool(s, "search_notes", searchNotesTool)
	fastmcp.AddTool(s, "purge_notes", purgeNotesTool, fastmcp.Tags("admin"))
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	c := dialAs(web.URL, "reader-token")
	defer func() { _ = c.Close() }()
	fmt.Println(visibleTools(ctx, c))
	_, err := c.CallTool(ctx, "purge_notes", nil)
	fmt.Println(err)
	// Output:
	// [search_notes]
	// Authorization failed for tool 'purge_notes': insufficient scope (required: notes:admin)
}

func ExampleAuthMiddleware() {
	// Every tool needs notes:read, and a tool tagged admin needs
	// notes:admin as well.
	s := fastmcp.New("notes", fastmcp.WithMiddleware(
		fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("notes:read")),
		fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "notes:admin")),
	))
	fastmcp.AddTool(s, "purge_notes", purgeNotesTool, fastmcp.Tags("admin"))
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"no-scopes": {ClientID: "intern"},
	}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	defer web.Close()

	// One refusal names the scopes of both layers, so the client asks
	// for them in one re-authorization.
	ctx := context.Background()
	c := dialAs(web.URL, "no-scopes")
	defer func() { _ = c.Close() }()
	_, err := c.CallTool(ctx, "purge_notes", nil)
	fmt.Println(err)
	// Output:
	// Authorization failed for tool 'purge_notes': insufficient scope (required: notes:admin, notes:read)
}

// adminTool is a tool tagged admin, as a list shows it.
var adminTool = &mcp.Tool{Name: "purge_notes", Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []any{"admin"}}}}

// readerToken is a verified token that grants notes:read.
var readerToken = &fastmcp.VerifiedToken{ClientID: "reader", Scopes: []string{"notes:read"}}

func ExampleAuthContext() {
	a := fastmcp.AuthContext{Token: readerToken, Component: adminTool}
	tool, _ := a.Component.(*mcp.Tool)
	fmt.Println(a.Token.ClientID, tool.Name)
	// Output: reader purge_notes
}

func ExampleAuthContext_Tags() {
	a := fastmcp.AuthContext{Component: adminTool}
	fmt.Println(a.Tags())
	// Output: [admin]
}

// businessHours is a check that allows a request only during business
// hours; this one reads the hour from the token's claims.
type businessHours struct{}

func (businessHours) Allow(_ context.Context, a fastmcp.AuthContext) (bool, error) {
	if a.Token == nil {
		return false, nil
	}
	hour, _ := a.Token.Claims["hour"].(float64)
	return hour >= 9 && hour < 17, nil
}

func ExampleAuthCheck() {
	var check fastmcp.AuthCheck = businessHours{}
	token := &fastmcp.VerifiedToken{ClientID: "reader", Claims: map[string]any{"hour": 22.0}}

	ok, err := check.Allow(context.Background(), fastmcp.AuthContext{Token: token})
	fmt.Println(ok, err)
	// Output: false <nil>
}

func ExampleAuthCheckFunc() {
	// A check that needs a verified email address, and says so.
	verifiedEmail := fastmcp.AuthCheckFunc(func(_ context.Context, a fastmcp.AuthContext) (bool, error) {
		if a.Token == nil || a.Token.Claims["email_verified"] != true {
			return false, &fastmcp.AuthorizationError{Message: "verify your email address first"}
		}
		return true, nil
	})

	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "share_note", func(context.Context, struct{}) (string, error) {
		return "shared", nil
	}, fastmcp.Authorize(verifiedEmail))

	_, err := fastmcp.RunAuthChecks(context.Background(), fastmcp.AuthContext{Token: readerToken}, verifiedEmail)
	fmt.Println(err)
	// Output: verify your email address first
}

func ExampleAuthCheckFunc_Allow() {
	everyone := fastmcp.AuthCheckFunc(func(context.Context, fastmcp.AuthContext) (bool, error) {
		return true, nil
	})
	ok, err := everyone.Allow(context.Background(), fastmcp.AuthContext{})
	fmt.Println(ok, err)
	// Output: true <nil>
}

func ExampleRequireScopes() {
	check := fastmcp.RequireScopes("notes:read", "notes:write")
	ok, _ := check.Allow(context.Background(), fastmcp.AuthContext{Token: readerToken})
	fmt.Println(ok)
	// Output: false
}

func ExampleRestrictTag() {
	check := fastmcp.RestrictTag("admin", "notes:admin")
	ctx := context.Background()
	untagged, _ := check.Allow(ctx, fastmcp.AuthContext{Token: readerToken, Component: &mcp.Tool{Name: "search_notes"}})
	tagged, _ := check.Allow(ctx, fastmcp.AuthContext{Token: readerToken, Component: adminTool})
	fmt.Println(untagged, tagged)
	// Output: true false
}

// keycloakRealmRoles reads the realm roles of a Keycloak token.
func keycloakRealmRoles(claims map[string]any) any {
	realm, _ := claims["realm_access"].(map[string]any)
	return realm["roles"]
}

func ExampleRequireRoles() {
	check := fastmcp.RequireRoles(keycloakRealmRoles, "editor")
	token := &fastmcp.VerifiedToken{ClientID: "app", Claims: map[string]any{
		"realm_access": map[string]any{"roles": []any{"viewer", "editor"}},
	}}

	ok, _ := check.Allow(context.Background(), fastmcp.AuthContext{Token: token})
	fmt.Println(ok)
	// Output: true
}

func ExampleRunAuthChecks() {
	ok, err := fastmcp.RunAuthChecks(context.Background(),
		fastmcp.AuthContext{Token: readerToken, Component: adminTool},
		fastmcp.RequireScopes("notes:read"),
		fastmcp.RestrictTag("admin", "notes:admin"),
	)
	fmt.Println(ok, err)
	// Output: false <nil>
}

func ExampleAuthorizationError() {
	_, err := fastmcp.RunAuthChecks(context.Background(), fastmcp.AuthContext{},
		fastmcp.AuthCheckFunc(func(context.Context, fastmcp.AuthContext) (bool, error) {
			return false, &fastmcp.AuthorizationError{Message: "the notes are locked for an audit"}
		}))
	authErr, ok := errors.AsType[*fastmcp.AuthorizationError](err)
	fmt.Println(ok, authErr.Message)
	// Output: true the notes are locked for an audit
}

func ExampleAuthorizationError_Error() {
	err := &fastmcp.AuthorizationError{Message: "the notes are locked for an audit"}
	fmt.Println(err.Error())
	// Output: the notes are locked for an audit
}

func ExampleInsufficientScopeError() {
	err := &fastmcp.InsufficientScopeError{RequiredScopes: []string{"notes:admin"}}
	fmt.Println(strings.Join(err.RequiredScopes, " "))
	// Output: notes:admin
}

func ExampleInsufficientScopeError_Error() {
	err := &fastmcp.InsufficientScopeError{RequiredScopes: []string{"notes:read", "notes:admin"}}
	fmt.Println(err.Error())
	// Output: Insufficient scope. Required: notes:read, notes:admin
}

func ExampleInsufficientScopeError_Unwrap() {
	var err error = &fastmcp.InsufficientScopeError{RequiredScopes: []string{"notes:admin"}}
	_, ok := errors.AsType[*fastmcp.AuthorizationError](err)
	fmt.Println(ok)
	// Output: true
}

// adminOnlyMiddleware hides components tagged admin from a caller without
// notes:admin.
var adminOnlyMiddleware = fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "notes:admin"))

func ExampleAuthMiddleware_OnListTools() {
	// Outside a server there is no token, so a tool tagged admin is left
	// out.
	res, _ := adminOnlyMiddleware.OnListTools(context.Background(), &mcp.ListToolsRequest{},
		nextReturns[*mcp.ListToolsRequest](&mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "search_notes"}, adminTool}}))
	fmt.Println(len(res.Tools), res.Tools[0].Name)
	// Output: 1 search_notes
}

func ExampleAuthMiddleware_OnListResources() {
	audit := &mcp.Resource{URI: "notes://audit", Meta: adminTool.Meta}
	res, _ := adminOnlyMiddleware.OnListResources(context.Background(), &mcp.ListResourcesRequest{},
		nextReturns[*mcp.ListResourcesRequest](&mcp.ListResourcesResult{Resources: []*mcp.Resource{{URI: "notes://readme"}, audit}}))
	fmt.Println(len(res.Resources), res.Resources[0].URI)
	// Output: 1 notes://readme
}

func ExampleAuthMiddleware_OnListResourceTemplates() {
	audit := &mcp.ResourceTemplate{URITemplate: "audit://{day}", Meta: adminTool.Meta}
	res, _ := adminOnlyMiddleware.OnListResourceTemplates(context.Background(), &mcp.ListResourceTemplatesRequest{},
		nextReturns[*mcp.ListResourceTemplatesRequest](&mcp.ListResourceTemplatesResult{
			ResourceTemplates: []*mcp.ResourceTemplate{{URITemplate: "notes://{name}"}, audit},
		}))
	fmt.Println(len(res.ResourceTemplates), res.ResourceTemplates[0].URITemplate)
	// Output: 1 notes://{name}
}

func ExampleAuthMiddleware_OnListPrompts() {
	purge := &mcp.Prompt{Name: "plan_purge", Meta: adminTool.Meta}
	res, _ := adminOnlyMiddleware.OnListPrompts(context.Background(), &mcp.ListPromptsRequest{},
		nextReturns[*mcp.ListPromptsRequest](&mcp.ListPromptsResult{Prompts: []*mcp.Prompt{{Name: "review"}, purge}}))
	fmt.Println(len(res.Prompts), res.Prompts[0].Name)
	// Output: 1 review
}

// adminServer serves search_notes, and the tool, prompt, and resource
// template purge_notes, plan_purge, and audit://{day}, tagged admin,
// behind adminOnlyMiddleware.
func adminServer() *fastmcp.Server {
	s := fastmcp.New("notes", fastmcp.WithMiddleware(adminOnlyMiddleware))
	fastmcp.AddTool(s, "search_notes", searchNotesTool)
	fastmcp.AddTool(s, "purge_notes", purgeNotesTool, fastmcp.Tags("admin"))
	fastmcp.AddPrompt(s, "plan_purge", func(context.Context, struct{}) (string, error) {
		return "Plan the purge.", nil
	}, fastmcp.Tags("admin"))
	fastmcp.AddResourceTemplate(s, "audit://{day}", func(_ context.Context, p struct {
		Day string `json:"day"`
	},
	) (string, error) {
		return "audit of " + p.Day, nil
	}, fastmcp.Tags("admin"), fastmcp.Complete("day", func(context.Context, string, map[string]string) ([]string, error) {
		return []string{"monday"}, nil
	}))
	return s
}

// inMemory connects to s in memory, where there is no token.
func inMemory(s *fastmcp.Server) *client.Client {
	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	return c
}

func ExampleAuthMiddleware_OnCallTool() {
	c := inMemory(adminServer())
	defer func() { _ = c.Close() }()

	_, err := c.CallTool(context.Background(), "purge_notes", nil)
	fmt.Println(err)
	// Output: Authorization failed for tool 'purge_notes': not found or not authorized
}

func ExampleAuthMiddleware_OnGetPrompt() {
	c := inMemory(adminServer())
	defer func() { _ = c.Close() }()

	_, err := c.GetPrompt(context.Background(), "plan_purge", nil)
	fmt.Println(err)
	// Output: calling "prompts/get": Authorization failed for prompt 'plan_purge': not found or not authorized
}

func ExampleAuthMiddleware_CheckResourceAccess() {
	c := inMemory(adminServer())
	defer func() { _ = c.Close() }()

	_, err := c.ReadResource(context.Background(), "audit://monday")
	fmt.Println(err)
	// Output: calling "resources/read": Authorization failed for resource 'audit://monday': not found or not authorized
}

func ExampleAuthMiddleware_OnComplete() {
	c := inMemory(adminServer())
	defer func() { _ = c.Close() }()

	ref := &mcp.CompleteReference{Type: "ref/resource", URI: "audit://{day}"}
	_, err := c.Complete(context.Background(), ref, "day", "", nil)
	fmt.Println(err)
	// Output: calling "completion/complete": unknown resource template "audit://{day}"
}

// statusInjector is middleware that serves a "server_status" tool of its
// own, and keeps the contract of fastmcp.ToolInjector, so auth checks
// apply to the tool. Only a caller with ops:read sees it.
type statusInjector struct {
	fastmcp.BaseMiddleware
}

var statusTool = &mcp.Tool{Name: "server_status", InputSchema: map[string]any{"type": "object"}}

var opsOnly = fastmcp.RequireScopes("ops:read")

func (statusInjector) InjectedTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	if name != statusTool.Name {
		return nil, false
	}
	hidden, _ := fastmcp.CheckToolAccess(ctx, statusTool, opsOnly)
	return statusTool, !hidden
}

func (statusInjector) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	// A tool the caller may not see or use is left out of the list.
	if hidden, refusal := fastmcp.CheckToolAccess(ctx, statusTool, opsOnly); hidden || refusal != nil {
		return res, nil //nolint:nilerr // a refusal hides the tool; the list itself succeeded
	}
	out := *res
	out.Tools = append(slices.Clone(res.Tools), statusTool)
	return &out, nil
}

func (statusInjector) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if req.Params.Name != statusTool.Name {
		return next(ctx, req)
	}
	hidden, err := fastmcp.CheckToolAccess(ctx, statusTool, opsOnly)
	if hidden {
		return next(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("all systems normal")}}, nil
}

func ExampleToolInjector() {
	var _ fastmcp.ToolInjector = statusInjector{}

	s := fastmcp.New("notes", fastmcp.WithMiddleware(statusInjector{}))
	fastmcp.AddTool(s, "search_notes", searchNotesTool)

	// In memory there is no token, so the tool is hidden.
	c := inMemory(s)
	defer func() { _ = c.Close() }()
	fmt.Println(visibleTools(context.Background(), c))
	// Output: [search_notes]
}

func ExampleCheckToolAccess() {
	// Outside a request no AuthMiddleware applies, so only the tool's own
	// checks decide.
	hidden, err := fastmcp.CheckToolAccess(context.Background(), statusTool, opsOnly)
	fmt.Println(hidden, err)
	// Output: true <nil>
}
