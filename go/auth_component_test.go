package fastmcp_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// scopeTokens is an auth provider that verifies every token as granting
// the comma-separated scopes it names, "none" as granting none. Each scope
// is also a role in the roles claim, and the token is its own subject.
type scopeTokens struct{ fastmcp.BaseAuthProvider }

func (scopeTokens) VerifyToken(_ context.Context, token string) (*fastmcp.VerifiedToken, error) {
	scopes := []string{}
	if token != "none" {
		scopes = strings.Split(token, ",")
	}
	roles := make([]any, len(scopes))
	for i, s := range scopes {
		roles[i] = s
	}
	return &fastmcp.VerifiedToken{
		Token: token, ClientID: "client", Subject: "user-" + token, Scopes: scopes,
		Claims: map[string]any{"iss": "https://idp.example.com", "roles": roles},
	}, nil
}

// connectAs serves s over HTTP and connects a client that sends token,
// which scopeTokens verifies. With token "", the server has no auth and
// the client sends no token.
func connectAs(t *testing.T, s *fastmcp.Server, token string) *mcp.ClientSession {
	t.Helper()
	var opts []fastmcp.HandlerOption
	if token != "" {
		opts = append(opts, fastmcp.Auth(scopeTokens{}))
	}
	srv := httptest.NewServer(s.Handler(opts...))
	t.Cleanup(srv.Close)
	if token == "" {
		return connectHTTP(t, srv.URL)
	}
	cs, err := connectWithToken(t, srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func hello(context.Context, struct{}) (string, error) { return "hello", nil }

func helloResource(context.Context) (string, error) { return "hello", nil }

type idParams struct {
	ID string `json:"id"`
}

func helloTemplate(context.Context, idParams) (string, error) { return "hello", nil }

type topicArgs struct {
	Topic string `json:"topic"`
}

func helloPrompt(context.Context, topicArgs) (string, error) { return "hello", nil }

// needsAdmin gives a component a check that needs the admin scope.
var needsAdmin = fastmcp.Authorize(fastmcp.RequireScopes("admin"))

// guardedServer has a public and an admin-only component of each kind.
func guardedServer() *fastmcp.Server {
	s := fastmcp.New("guarded", withTestStateKey(), quiet(),
		fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
			return &fastmcp.Completion{Values: []string{"any"}}, nil
		}))
	fastmcp.AddTool(s, "public", hello)
	fastmcp.AddTool(s, "secret", hello, needsAdmin)
	fastmcp.AddResource(s, "data://public", helloResource)
	fastmcp.AddResource(s, "data://secret", helloResource, needsAdmin)
	fastmcp.AddResourceTemplate(s, "secret://{id}", helloTemplate, needsAdmin)
	fastmcp.AddResourceTemplate(s, "public://{id}", helloTemplate)
	fastmcp.AddPrompt(s, "public", helloPrompt)
	fastmcp.AddPrompt(s, "secret", helloPrompt, needsAdmin)
	return s
}

// listed returns every name and URI the four lists show.
func listed(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		names = append(names, "tool "+tool.Name)
	}
	resources, err := cs.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resources.Resources {
		names = append(names, "resource "+r.URI)
	}
	templates, err := cs.ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range templates.ResourceTemplates {
		names = append(names, "template "+r.URITemplate)
	}
	prompts, err := cs.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range prompts.Prompts {
		names = append(names, "prompt "+p.Name)
	}
	return names
}

func TestAuthorizeHidesComponentsFromLists(t *testing.T) {
	t.Parallel()
	public := []string{"tool public", "resource data://public", "template public://{id}", "prompt public"}
	all := []string{
		"tool public", "tool secret", "resource data://public", "resource data://secret",
		"template public://{id}", "template secret://{id}", "prompt public", "prompt secret",
	}
	cases := map[string]struct {
		token string
		want  []string
	}{
		"no token":      {"", public},
		"another scope": {"read", public},
		"no scopes":     {"none", public},
		"the scope":     {"admin,read", all},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := listed(t, connectAs(t, guardedServer(), c.token)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// answer is what a client gets for one request: its result as JSON, or
// its error.
func answer(res any, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	raw, _ := json.Marshal(res)
	return "result: " + string(raw)
}

// probes sends one request of each kind that names a secret component.
var probes = map[string]func(context.Context, *mcp.ClientSession) string{
	"call": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.CallTool(ctx, &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}}))
	},
	"read": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://secret"}))
	},
	"read through a template": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "secret://1"}))
	},
	"get": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "secret", Arguments: map[string]string{"topic": "x"}}))
	},
	"complete a prompt": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.Complete(ctx, &mcp.CompleteParams{
			Ref: &mcp.CompleteReference{Type: "ref/prompt", Name: "secret"}, Argument: mcp.CompleteParamsArgument{Name: "topic"},
		}))
	},
	"complete a template": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.Complete(ctx, &mcp.CompleteParams{
			Ref: &mcp.CompleteReference{Type: "ref/resource", URI: "secret://{id}"}, Argument: mcp.CompleteParamsArgument{Name: "id"},
		}))
	},
}

// publicServer is guardedServer without its secret components.
func publicServer() *fastmcp.Server {
	s := fastmcp.New("guarded", withTestStateKey(), quiet(),
		fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
			return &fastmcp.Completion{Values: []string{"any"}}, nil
		}))
	fastmcp.AddTool(s, "public", hello)
	fastmcp.AddResource(s, "data://public", helloResource)
	fastmcp.AddResourceTemplate(s, "public://{id}", helloTemplate)
	fastmcp.AddPrompt(s, "public", helloPrompt)
	return s
}

func TestAHiddenComponentAnswersAsOneThatIsNotServed(t *testing.T) {
	t.Parallel()
	for name, probe := range probes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hidden := probe(t.Context(), connectAs(t, guardedServer(), "read"))
			absent := probe(t.Context(), connectAs(t, publicServer(), "read"))
			if hidden != absent || !strings.HasPrefix(hidden, "error: ") {
				t.Fatalf("hidden: %s\nabsent: %s", hidden, absent)
			}
		})
	}
}

func TestACallerWithTheScopeUsesTheComponents(t *testing.T) {
	t.Parallel()
	for name, probe := range probes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := probe(t.Context(), connectAs(t, guardedServer(), "admin")); !strings.HasPrefix(got, "result: ") {
				t.Fatal(got)
			}
		})
	}
}

func TestComponentChecksPassOverStdioAndDenyInMemory(t *testing.T) {
	t.Parallel()
	want := map[string]bool{"memory": false, "stdio": true, "http": false}
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			tools, err := tr.Connect(t, guardedServer()).ListTools(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got := slices.ContainsFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == "secret" })
			if got != want[tr.Name] {
				t.Fatalf("secret listed: %v", got)
			}
		})
	}
}

// twinned has its own admin-only tool, prompt, and resource named secret,
// and a provider that serves a tool, prompt, and resource of the same
// names. With removed, it has removed its own.
func twinned(removed bool) *fastmcp.Server {
	s := fastmcp.New("twinned", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "secret", hello, needsAdmin)
	fastmcp.AddPrompt(s, "secret", helloPrompt, needsAdmin)
	fastmcp.AddResource(s, "data://secret", helloResource, needsAdmin)
	s.AddProvider(fixedProvider{name: "provider", tools: []string{"secret"}, prompts: []string{"secret"}, resources: []string{"data://secret"}})
	if removed {
		s.RemoveTool("secret")
		s.RemovePrompt("secret")
		s.RemoveResource("data://secret")
	}
	return s
}

func TestAProviderTwinDoesNotStandInForAHiddenComponent(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		removed bool
		want    []string
	}{
		"hidden":  {false, nil},
		"removed": {true, []string{"tool secret", "resource data://secret", "prompt secret"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connectAs(t, twinned(c.removed), "read")
			_, callErr := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}})
			_, readErr := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "data://secret"})
			_, getErr := cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "secret"})
			got := listed(t, cs)
			if !reflect.DeepEqual(got, c.want) || (callErr == nil) != c.removed || (readErr == nil) != c.removed || (getErr == nil) != c.removed {
				t.Fatalf("got %q, %v, %v, %v", got, callErr, readErr, getErr)
			}
		})
	}
}

// TestReplacingAComponentReplacesItsChecks adds a component twice: the
// second registration's checks, or none, are the ones that apply.
func TestReplacingAComponentReplacesItsChecks(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		first, second []fastmcp.ToolOption
		want          []string
	}{
		"guarded, then open":    {[]fastmcp.ToolOption{needsAdmin}, nil, []string{"tool api"}},
		"open, then guarded":    {nil, []fastmcp.ToolOption{needsAdmin}, nil},
		"guarded, then guarded": {[]fastmcp.ToolOption{needsAdmin}, []fastmcp.ToolOption{fastmcp.Authorize(fastmcp.RequireScopes("read"))}, []string{"tool api"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("api", withTestStateKey(), quiet())
			fastmcp.AddTool(s, "api", hello, c.first...)
			fastmcp.AddTool(s, "api", hello, c.second...)
			if got := listed(t, connectAs(t, s, "read")); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// hyphenParams has a variable whose name the SDK form of a template
// escapes.
type hyphenParams struct {
	ItemID string `json:"item-id"`
}

// TestComponentChecksSeeTheComponent checks that a check sees a component
// as clients list it.
func TestComponentChecksSeeTheComponent(t *testing.T) {
	t.Parallel()
	var seen []string
	record := fastmcp.Authorize(fastmcp.AuthCheckFunc(func(_ context.Context, a fastmcp.AuthContext) (bool, error) {
		switch c := a.Component.(type) {
		case *mcp.Tool:
			seen = append(seen, "tool "+c.Name+" "+strings.Join(a.Tags(), ","))
		case *mcp.ResourceTemplate:
			seen = append(seen, "template "+c.URITemplate+" "+strings.Join(a.Tags(), ","))
		}
		return true, nil
	}))
	s := fastmcp.New("api", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "api", hello, record, fastmcp.Tags("admin"))
	fastmcp.AddResourceTemplate(s, "data://{item-id}", func(context.Context, hyphenParams) (string, error) { return "", nil }, record)

	c := fastmcptest.Connect(t, s)
	_, _ = c.ListTools(t.Context())
	_, _ = c.ListResourceTemplates(t.Context())

	want := []string{"tool api admin", "template data://{item-id} "}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("got %q", seen)
	}
}

// TestAHiddenTemplateKeepsItsURIs reads a URI that the server's own
// admin-only template matches and that a provider also serves: the
// provider does not answer in the template's place, so the caller gets
// what it gets from a server that serves nothing there.
func TestAHiddenTemplateKeepsItsURIs(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, s *fastmcp.Server, token string) string {
		t.Helper()
		return answer(connectAs(t, s, token).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1"}))
	}
	guarded := func() *fastmcp.Server {
		s := fastmcp.New("guarded", withTestStateKey(), quiet())
		fastmcp.AddResourceTemplate(s, "secret://{id}", helloTemplate, needsAdmin)
		s.AddProvider(fixedProvider{name: "provider", resources: []string{"secret://1"}})
		return s
	}
	empty := fastmcp.New("guarded", withTestStateKey(), quiet())

	hidden, absent, allowed := read(t, guarded(), "read"), read(t, empty, "read"), read(t, guarded(), "admin")
	shown := listed(t, connectAs(t, guarded(), "read"))

	if hidden != absent || !strings.Contains(allowed, `"text":"hello"`) || len(shown) != 0 {
		t.Fatalf("hidden %s\nabsent %s\nallowed %s\nlisted %q", hidden, absent, allowed, shown)
	}
}

// TestAHiddenTemplateDoesNotTakeAURIFromAVisibleOne reads a URI that a
// visible template answers and a hidden one added after it also matches:
// the visible one answers, as it would without the hidden one.
func TestAHiddenTemplateDoesNotTakeAURIFromAVisibleOne(t *testing.T) {
	t.Parallel()
	build := func(withHidden bool) *fastmcp.Server {
		s := fastmcp.New("files", withTestStateKey(), quiet())
		fastmcp.AddResourceTemplate(s, "files://{id}", helloTemplate)
		if withHidden {
			fastmcp.AddResourceTemplate(s, "files://{ID}", func(context.Context, struct {
				ID string `json:"ID"`
			},
			) (string, error) {
				return "secret", nil
			}, needsAdmin)
		}
		return s
	}
	read := func(s *fastmcp.Server) string {
		cs := connectAs(t, s, "read")
		return answer(cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "files://1"})) + " | " +
			answer(cs.ListResourceTemplates(t.Context(), nil))
	}

	if hidden, absent := read(build(true)), read(build(false)); hidden != absent {
		t.Fatalf("hidden: %s\nabsent: %s", hidden, absent)
	}
}
