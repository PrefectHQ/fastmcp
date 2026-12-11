package fastmcp_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// middlewareServer serves the tool, resource, template, and prompt named
// "api", "data://api", "data://{id}", and "api", tagged admin when admin
// is set, behind middleware.
func middlewareServer(admin bool, middleware ...fastmcp.Middleware) *fastmcp.Server {
	s := fastmcp.New("api", withTestStateKey(), quiet(), fastmcp.WithMiddleware(middleware...))
	var tags []fastmcp.ComponentOption
	if admin {
		tags = append(tags, fastmcp.Tags("admin"))
	}
	fastmcp.AddTool(s, "api", hello, toolOpts(tags)...)
	fastmcp.AddResource(s, "data://api", helloResource, resourceOpts(tags)...)
	fastmcp.AddResourceTemplate(s, "data://{id}", helloTemplate, resourceOpts(tags)...)
	fastmcp.AddPrompt(s, "api", helloPrompt, promptOpts(tags)...)
	return s
}

func toolOpts(opts []fastmcp.ComponentOption) []fastmcp.ToolOption {
	out := make([]fastmcp.ToolOption, len(opts))
	for i, o := range opts {
		out[i] = o
	}
	return out
}

func resourceOpts(opts []fastmcp.ComponentOption) []fastmcp.ResourceOption {
	out := make([]fastmcp.ResourceOption, len(opts))
	for i, o := range opts {
		out[i] = o
	}
	return out
}

func promptOpts(opts []fastmcp.ComponentOption) []fastmcp.PromptOption {
	out := make([]fastmcp.PromptOption, len(opts))
	for i, o := range opts {
		out[i] = o
	}
	return out
}

func TestAuthMiddlewareFiltersEveryList(t *testing.T) {
	t.Parallel()
	all := []string{"tool api", "resource data://api", "template data://{id}", "prompt api"}
	cases := map[string]struct {
		check fastmcp.AuthCheck
		admin bool
		token string
		want  []string
	}{
		"no token":                        {fastmcp.RequireScopes("api"), false, "", nil},
		"the scope":                       {fastmcp.RequireScopes("api"), false, "api", all},
		"another scope":                   {fastmcp.RequireScopes("api"), false, "read", nil},
		"untagged, restricted tag":        {fastmcp.RestrictTag("admin", "admin"), false, "read", all},
		"tagged, restricted tag":          {fastmcp.RestrictTag("admin", "admin"), true, "read", nil},
		"tagged, restricted tag, scope":   {fastmcp.RestrictTag("admin", "admin"), true, "admin", all},
		"a check that denies with reason": {verdict(true, &fastmcp.AuthorizationError{Message: "no"}), false, "api", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := middlewareServer(c.admin, fastmcp.NewAuthMiddleware(c.check))
			if got := listed(t, connectAs(t, s, c.token)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// callOutcome calls the tool name and renders what the client gets.
func callOutcome(t *testing.T, cs *mcp.ClientSession, name string) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err != nil {
		return "error: " + err.Error()
	}
	content, _ := res.Content[0].(*mcp.TextContent)
	text := content.Text
	if res.IsError {
		return "tool error: " + text
	}
	return text
}

// tenantCheck is an opaque check, such as a tenant policy, that allows
// when allow is set.
func tenantCheck(allow bool) fastmcp.AuthCheck { return verdict(allow, nil) }

func TestAuthMiddlewareRefusesACall(t *testing.T) {
	t.Parallel()
	notFound := "tool error: Authorization failed for tool 'api': not found or not authorized"
	short := func(scopes string) string {
		return "tool error: Authorization failed for tool 'api': insufficient scope (required: " + scopes + ")"
	}
	scope := fastmcp.RequireScopes
	roles := fastmcp.RequireRoles(func(c map[string]any) any { return c["roles"] }, "admin")
	auth := func(checks ...fastmcp.AuthCheck) fastmcp.Middleware { return fastmcp.NewAuthMiddleware(checks...) }
	cases := map[string]struct {
		middleware []fastmcp.Middleware
		token      string
		want       string
	}{
		"allowed":                                 {[]fastmcp.Middleware{auth(scope("api"))}, "api,read", "hello"},
		"no token is not a shortfall":             {[]fastmcp.Middleware{auth(scope("api"))}, "", notFound},
		"names only the missing scopes":           {[]fastmcp.Middleware{auth(scope("read", "api"))}, "read", short("api")},
		"unions the checks":                       {[]fastmcp.Middleware{auth(scope("read"), scope("write"))}, "none", short("read, write")},
		"drops a granted scope":                   {[]fastmcp.Middleware{auth(scope("read"), scope("write"))}, "read", short("write")},
		"an opaque denial names no scope":         {[]fastmcp.Middleware{auth(tenantCheck(false), scope("admin"))}, "read", notFound},
		"an opaque denial after a scope check":    {[]fastmcp.Middleware{auth(scope("admin"), tenantCheck(false))}, "read", notFound},
		"a role denial names no scope":            {[]fastmcp.Middleware{auth(scope("api"), roles)}, "read", notFound},
		"a held role leaves the shortfall":        {[]fastmcp.Middleware{auth(scope("api"), roles)}, "admin", short("api")},
		"unions the chain":                        {[]fastmcp.Middleware{auth(scope("admin")), auth(scope("write"))}, "none", short("admin, write")},
		"the chain drops a granted scope":         {[]fastmcp.Middleware{auth(scope("admin")), auth(scope("write"))}, "admin", short("write")},
		"an opaque denial in the chain":           {[]fastmcp.Middleware{auth(tenantCheck(false)), auth(scope("write"))}, "none", notFound},
		"an opaque sibling hides its scopes":      {[]fastmcp.Middleware{auth(scope("admin")), auth(tenantCheck(true), scope("write"))}, "none", short("admin")},
		"the chain stops at an opaque layer":      {[]fastmcp.Middleware{auth(scope("admin")), auth(tenantCheck(true)), auth(scope("write"))}, "none", short("admin")},
		"consecutive scope layers":                {[]fastmcp.Middleware{auth(scope("admin")), auth(scope("write")), auth(scope("delete"))}, "none", short("admin, delete, write")},
		"other middleware in the chain":           {[]fastmcp.Middleware{auth(scope("admin")), fastmcp.BaseMiddleware{}, auth(scope("write"))}, "none", short("admin, write")},
		"a layer outside the chain names itself":  {[]fastmcp.Middleware{embedded{fastmcp.NewAuthMiddleware(scope("admin"))}, auth(scope("write"))}, "none", short("admin")},
		"a check's own reason":                    {[]fastmcp.Middleware{auth(verdict(false, &fastmcp.AuthorizationError{Message: "verify your email"}))}, "api", "tool error: verify your email"},
		"an untagged restricted tag adds nothing": {[]fastmcp.Middleware{auth(scope("api"), fastmcp.RestrictTag("admin", "admin"))}, "read", short("api")},
		"a broken check denies":                   {[]fastmcp.Middleware{auth(verdict(true, errors.New("database down")))}, "api", notFound},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := callOutcome(t, connectAs(t, middlewareServer(false, c.middleware...), c.token), "api"); got != c.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// embedded is a middleware that runs an AuthMiddleware's hooks as its
// own, so the chain holds it and not the AuthMiddleware.
type embedded struct{ *fastmcp.AuthMiddleware }

func TestAuthMiddlewareRefusalsAreShownWhenErrorsAreMasked(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("api", withTestStateKey(), quiet(), fastmcp.WithMaskErrorDetails(),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api"))))
	fastmcp.AddTool(s, "api", hello)

	got := callOutcome(t, connectAs(t, s, "read"), "api")

	if want := "tool error: Authorization failed for tool 'api': insufficient scope (required: api)"; got != want {
		t.Fatalf("got %q", got)
	}
}

func TestAuthMiddlewareSaysNotFoundForAComponentHiddenByItsOwnChecks(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("api", withTestStateKey(), quiet(),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(verdict(true, nil))))
	fastmcp.AddTool(s, "secret", hello, needsAdmin)
	fastmcp.AddTool(s, "public", hello)
	cs := connectAs(t, s, "read")

	got := []string{callOutcome(t, cs, "secret"), callOutcome(t, cs, "absent"), callOutcome(t, cs, "public")}

	want := []string{
		"tool error: Authorization failed for tool 'secret': not found or not authorized",
		"tool error: Authorization failed for tool 'absent': not found or not authorized",
		"hello",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestAuthMiddlewareRefusesReadsAndGets(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		probe func(context.Context, *mcp.ClientSession) string
		want  string
	}{
		"read": {
			func(ctx context.Context, cs *mcp.ClientSession) string {
				return answer(cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://api"}))
			},
			"Authorization failed for resource 'data://api': insufficient scope (required: api)",
		},
		"read through a template": {
			func(ctx context.Context, cs *mcp.ClientSession) string {
				return answer(cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://7"}))
			},
			"Authorization failed for resource 'data://7': insufficient scope (required: api)",
		},
		"read what nothing serves": {
			func(ctx context.Context, cs *mcp.ClientSession) string {
				return answer(cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "other://7"}))
			},
			"Authorization failed for resource 'other://7': not found or not authorized",
		},
		"get": {
			func(ctx context.Context, cs *mcp.ClientSession) string {
				return answer(cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "api", Arguments: map[string]string{"topic": "x"}}))
			},
			"Authorization failed for prompt 'api': insufficient scope (required: api)",
		},
		"get what nothing serves": {
			func(ctx context.Context, cs *mcp.ClientSession) string {
				return answer(cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "absent"}))
			},
			"Authorization failed for prompt 'absent': not found or not authorized",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := middlewareServer(false, fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api")))
			if got := c.probe(t.Context(), connectAs(t, s, "read")); !strings.HasSuffix(got, ": "+c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAuthMiddlewareAllowsReadsAndGetsWithTheScope(t *testing.T) {
	t.Parallel()
	s := middlewareServer(false, fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api")))
	cs := connectAs(t, s, "api")

	read, readErr := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "data://7"})
	got, getErr := cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "api", Arguments: map[string]string{"topic": "x"}})

	if readErr != nil || getErr != nil || read.Contents[0].Text != "hello" || len(got.Messages) != 1 {
		t.Fatalf("got %v, %v", readErr, getErr)
	}
}

// adminFiles serves a fixed resource at files://readme, untagged, which
// the template files://{name}, tagged admin, also matches.
func adminFiles(provided bool) *fastmcp.Server {
	s := fastmcp.New("files", withTestStateKey(), quiet(),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin"))))
	fastmcp.AddResourceTemplate(s, "files://{id}", helloTemplate, fastmcp.Tags("admin"))
	if provided {
		s.AddProvider(fixedProvider{name: "provider", resources: []string{"files://readme"}})
	} else {
		fastmcp.AddResource(s, "files://readme", helloResource)
	}
	return s
}

func TestAuthMiddlewareChecksEveryComponentThatCouldAnswerARead(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		provided bool
		want     string
	}{
		// The server's own fixed resource always answers first, so only
		// it is checked.
		"own resource": {false, "hello"},
		// The template answers before a provider's resource, so the read
		// must pass both.
		"provider's resource": {true, "Authorization failed for resource 'files://readme': insufficient scope (required: admin)"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := connectAs(t, adminFiles(c.provided), "read").ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "files://readme"})
			got := ""
			if err != nil {
				got = err.Error()
			} else {
				got = res.Contents[0].Text
			}
			if !strings.Contains(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAuthMiddlewareRefusesCompletionAsUnknown(t *testing.T) {
	t.Parallel()
	server := func(admin bool) *fastmcp.Server {
		s := middlewareServer(admin, fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin")))
		fastmcp.AddPrompt(s, "other", helloPrompt, fastmcp.Complete("topic", startsWith("x")))
		return s
	}
	cases := map[string]struct {
		ref   *mcp.CompleteReference
		arg   string
		admin bool
		token string
		want  string
	}{
		"prompt, denied":      {&mcp.CompleteReference{Type: "ref/prompt", Name: "api"}, "topic", true, "read", `error: calling "completion/complete": sending "completion/complete": unknown prompt "api": rejected by transport: Bad Request`},
		"prompt, allowed":     {&mcp.CompleteReference{Type: "ref/prompt", Name: "api"}, "topic", true, "admin", "result: "},
		"prompt, untagged":    {&mcp.CompleteReference{Type: "ref/prompt", Name: "api"}, "topic", false, "read", "result: "},
		"template, denied":    {&mcp.CompleteReference{Type: "ref/resource", URI: "data://{id}"}, "id", true, "read", `error: calling "completion/complete": sending "completion/complete": unknown resource template "data://{id}": rejected by transport: Bad Request`},
		"template, allowed":   {&mcp.CompleteReference{Type: "ref/resource", URI: "data://{id}"}, "id", true, "admin", "result: "},
		"an unknown prompt":   {&mcp.CompleteReference{Type: "ref/prompt", Name: "absent"}, "topic", true, "read", `error: calling "completion/complete": sending "completion/complete": unknown prompt "absent": rejected by transport: Bad Request`},
		"an unknown template": {&mcp.CompleteReference{Type: "ref/resource", URI: "absent://{id}"}, "id", true, "read", `error: calling "completion/complete": sending "completion/complete": unknown resource template "absent://{id}": rejected by transport: Bad Request`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connectAs(t, server(c.admin), c.token)
			got := answer(cs.Complete(t.Context(), &mcp.CompleteParams{Ref: c.ref, Argument: mcp.CompleteParamsArgument{Name: c.arg}}))
			if !strings.HasPrefix(got, c.want) {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestAuthMiddlewarePassesEveryCheckOverStdio(t *testing.T) {
	t.Parallel()
	s := middlewareServer(false, fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api")))
	fastmcp.AddPrompt(s, "other", helloPrompt, fastmcp.Complete("topic", startsWith("x")))
	c := fastmcptest.Transports()[1].Connect(t, s) // stdio

	res, callErr := c.CallTool(t.Context(), "api", map[string]any{})
	read, readErr := c.ReadResource(t.Context(), "data://api")
	prompt, getErr := c.GetPrompt(t.Context(), "api", map[string]string{"topic": "x"})
	tools, listErr := c.ListTools(t.Context())
	_, completeErr := c.Complete(t.Context(), &mcp.CompleteReference{Type: "ref/prompt", Name: "other"}, "topic", "", nil)

	if err := errors.Join(callErr, readErr, getErr, listErr, completeErr); err != nil || res.IsError || len(read.Contents) != 1 || len(prompt.Messages) != 1 || len(tools) != 1 {
		t.Fatalf("got %v", err)
	}
}

func TestAuthMiddlewareLogsABrokenCheck(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("api", withTestStateKey(), logs.logger(),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(verdict(true, errors.New("database down")))))
	fastmcp.AddTool(s, "api", hello)

	_ = callOutcome(t, connectAs(t, s, "api"), "api")

	var messages []string
	for range len(logs.records) {
		if r := <-logs.records; r.Level == slog.LevelWarn {
			messages = append(messages, r.Message)
		}
	}
	if !reflect.DeepEqual(messages, []string{"fastmcp: an auth check failed; denying"}) {
		t.Fatalf("got %q", messages)
	}
}

// failingLists fails every list request that reaches it.
type failingLists struct{ fastmcp.BaseMiddleware }

func (failingLists) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if strings.HasSuffix(method, "/list") {
		return nil, errors.New("listing failed")
	}
	return next(ctx, method, req)
}

func TestAuthMiddlewarePassesOnAFailedList(t *testing.T) {
	t.Parallel()
	lists := map[string]func(context.Context, *mcp.ClientSession) error{
		"tools": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListTools(ctx, nil)
			return err
		},
		"resources": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListResources(ctx, nil)
			return err
		},
		"templates": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListResourceTemplates(ctx, nil)
			return err
		},
		"prompts": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListPrompts(ctx, nil)
			return err
		},
	}
	for name, list := range lists {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := middlewareServer(false, fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("api")), failingLists{})
			if err := list(t.Context(), connectAs(t, s, "api")); err == nil || !strings.HasSuffix(err.Error(), "listing failed") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAuthMiddlewareRefusesOutsideAServer(t *testing.T) {
	t.Parallel()
	m := fastmcp.NewAuthMiddleware(verdict(true, nil))
	ctx := t.Context()

	readErr := m.CheckResourceAccess(ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "data://api"}})
	_, completeErr := m.OnComplete(ctx, &mcp.CompleteRequest{Params: &mcp.CompleteParams{
		Ref: &mcp.CompleteReference{Type: "ref/resource", URI: "data://{id}"},
	}}, nil)

	got := []string{readErr.Error(), completeErr.Error()}
	want := []string{
		"Authorization failed for resource 'data://api': not found or not authorized",
		`unknown resource template "data://{id}"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestAuthMiddlewareChecksAProviderTemplateItCannotParse(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("files", withTestStateKey(), quiet(),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin"))))
	fastmcp.AddResource(s, "files://readme", helloResource, fastmcp.Tags("admin"))
	s.AddProvider(fixedProvider{name: "provider", templates: []string{"files://{"}, resources: []string{"other://x"}})
	s.AddProvider(taggedTemplates{})

	_, err := connectAs(t, s, "read").ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "other://x"})

	if err == nil || !strings.HasSuffix(err.Error(), "Authorization failed for resource 'other://x': insufficient scope (required: admin)") {
		t.Fatalf("got %v", err)
	}
}

// taggedTemplates lists a template it cannot serve, tagged admin, whose
// form does not parse.
type taggedTemplates struct{ fastmcp.BaseProvider }

func (taggedTemplates) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return []*mcp.ResourceTemplate{{
		URITemplate: "broken://{", Name: "broken",
		Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []any{"admin"}}},
	}}, nil
}
