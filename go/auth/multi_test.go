package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// failing is a source whose verifications all return err.
type failing struct {
	fastmcp.BaseAuthProvider
	err error
}

func (f failing) VerifyToken(context.Context, string) (*fastmcp.VerifiedToken, error) {
	return nil, f.err
}

func newMulti(t *testing.T, opts auth.MultiAuthOptions) *auth.MultiAuth {
	t.Helper()
	m, err := auth.NewMultiAuth(opts)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNewMultiAuthRefusesInvalidSources(t *testing.T) {
	t.Parallel()
	v := staticTokens()
	cases := []struct {
		name string
		opts auth.MultiAuthOptions
	}{
		{"no source", auth.MultiAuthOptions{}},
		{"server ID without a server", auth.MultiAuthOptions{ServerSourceID: "s", Verifiers: []auth.Source{{Verifier: v}}}},
		{"blank ID", auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: " ", Verifier: v}}}},
		{"padded ID", auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: "a ", Verifier: v}}}},
		{"repeated ID", auth.MultiAuthOptions{Server: v, ServerSourceID: "a", Verifiers: []auth.Source{{ID: "a", Verifier: v}}}},
		{"two of one type", auth.MultiAuthOptions{Verifiers: []auth.Source{{Verifier: v}, {Verifier: staticTokens()}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auth.NewMultiAuth(c.opts); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestMultiAuthTriesEachSourceInOrder(t *testing.T) {
	t.Parallel()
	down := errors.New("introspection endpoint is down")
	refused := failing{err: fastmcp.ErrInvalidToken}
	cases := []struct {
		name    string
		sources []auth.Source
		want    string
		err     error
	}{
		{"the second verifies", []auth.Source{{ID: "a", Verifier: refused}, {ID: "b", Verifier: staticTokens()}}, `["b","client-1",null,"user-1"]`, nil},
		{"an outage before a success", []auth.Source{{ID: "a", Verifier: failing{err: down}}, {ID: "b", Verifier: staticTokens()}}, `["b","client-1",null,"user-1"]`, nil},
		{"an outage and a refusal", []auth.Source{{ID: "a", Verifier: refused}, {ID: "b", Verifier: failing{err: down}}}, "", down},
		{"refusals", []auth.Source{{ID: "a", Verifier: refused}, {ID: "b", Verifier: failing{}}}, "", fastmcp.ErrInvalidToken},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := newMulti(t, auth.MultiAuthOptions{Verifiers: c.sources})

			got, err := m.VerifyToken(t.Context(), "good")

			if !errors.Is(err, c.err) || (got == nil) != (c.want == "") || got != nil && got.ClientID != c.want {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestMultiAuthEscapesTheQualifiedClientIDAsPythonDoes(t *testing.T) {
	t.Parallel()
	v := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"good": {ClientID: "c<1>", Subject: "note 🗒 Zürich"}}}
	m := newMulti(t, auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: "s", Verifier: v}}})

	got, err := m.VerifyToken(t.Context(), "good")

	if want := `["s","c<1>",null,"note \ud83d\uddd2 Z\u00fcrich"]`; err != nil || got.ClientID != want {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestMultiAuthSkipsATokenWhoseIssuerItCannotWrite(t *testing.T) {
	t.Parallel()
	odd := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"good": {ClientID: "c", Claims: map[string]any{"iss": []any{"a"}}},
	}}
	m := newMulti(t, auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: "odd", Verifier: odd}}})

	if _, err := m.VerifyToken(t.Context(), "good"); !errors.Is(err, fastmcp.ErrInvalidToken) {
		t.Fatalf("got %v", err)
	}
}

func TestMultiAuthTakesScopesAndRoutesFromItsServer(t *testing.T) {
	t.Parallel()
	server := remote(t, auth.RemoteAuthOptions{
		TokenVerifier:        renamedScopes{staticTokens("read")},
		AuthorizationServers: []string{"https://auth.example.com"},
		BaseURL:              "https://api.example.com",
		ScopesSupported:      []string{"read", "write"},
	})
	m := newMulti(t, auth.MultiAuthOptions{Server: server, Verifiers: []auth.Source{{Verifier: staticTokens()}}})

	got := map[string]any{
		"required":  m.RequiredScopes(),
		"supported": m.ScopesSupported(),
		"challenge": m.ChallengeScopes(nil),
		"resource":  m.ResourceURL("/mcp"),
		"routes":    len(m.Routes("/mcp")),
	}

	want := `{"challenge":["api://"],"required":["read"],"resource":"https://api.example.com/mcp","routes":1,"supported":["read","write"]}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Fatalf("got %s", b)
	}
}

func TestMultiAuthWithoutAServer(t *testing.T) {
	t.Parallel()
	one := newMulti(t, auth.MultiAuthOptions{
		Verifiers: []auth.Source{{Verifier: renamedScopes{staticTokens()}}}, RequiredScopes: []string{"read"}, BaseURL: "https://api.example.com",
	})
	two := newMulti(t, auth.MultiAuthOptions{
		Verifiers: []auth.Source{{ID: "a", Verifier: staticTokens()}, {ID: "b", Verifier: staticTokens()}}, RequiredScopes: []string{"read"},
	})

	got := map[string]any{
		"one challenge":   one.ChallengeScopes(nil),
		"one resource":    one.ResourceURL("/mcp"),
		"one routes":      one.Routes("/mcp"),
		"two challenge":   two.ChallengeScopes(nil),
		"two override":    two.ChallengeScopes([]string{"write"}),
		"two supported":   two.ScopesSupported(),
		"two no override": newMulti(t, auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: "a", Verifier: staticTokens()}, {ID: "b", Verifier: staticTokens()}}}).ChallengeScopes(nil),
	}

	want := `{"one challenge":["api://","read"],"one resource":"https://api.example.com/mcp","one routes":null,` +
		`"two challenge":["read"],"two no override":null,"two override":["write"],"two supported":["read"]}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Fatalf("got %s", b)
	}
}

// routed is a verifier that records the MCP paths its routes were built
// for, as a provider that binds itself to the path, such as an OAuth
// proxy, needs them.
type routed struct {
	fastmcp.BaseAuthProvider
	paths *[]string
}

func (routed) VerifyToken(context.Context, string) (*fastmcp.VerifiedToken, error) {
	return nil, fastmcp.ErrInvalidToken
}

func (r routed) Routes(mcpPath string) []fastmcp.AuthRoute {
	*r.paths = append(*r.paths, mcpPath)
	return []fastmcp.AuthRoute{{Path: "/verifier-route"}}
}

func TestMultiAuthBuildsEachVerifiersRoutes(t *testing.T) {
	t.Parallel()
	var withServer, without []string
	server := remote(t, auth.RemoteAuthOptions{
		TokenVerifier:        staticTokens(),
		AuthorizationServers: []string{"https://auth.example.com"},
		BaseURL:              "https://api.example.com",
	})
	got := map[string]any{
		"server routes":  len(newMulti(t, auth.MultiAuthOptions{Server: server, Verifiers: []auth.Source{{ID: "a", Verifier: routed{paths: &withServer}}}}).Routes("/mcp")),
		"no server":      newMulti(t, auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: "a", Verifier: routed{paths: &without}}}}).Routes("/api"),
		"with server":    withServer,
		"without server": without,
	}
	want := `{"no server":null,"server routes":1,"with server":["/mcp"],"without server":["/api"]}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Fatalf("got %s", b)
	}
}

func TestNestedMultiAuthKeepsTheOriginalClientID(t *testing.T) {
	t.Parallel()
	inner := newMulti(t, auth.MultiAuthOptions{Verifiers: []auth.Source{{ID: "inner", Verifier: staticTokens()}}})
	outer := newMulti(t, auth.MultiAuthOptions{Server: inner, ServerSourceID: "outer"})

	got, err := outer.VerifyToken(t.Context(), "good")

	if err != nil || got.OriginalClientID != "client-1" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestSourceIDNamesAnUndescribedProviderByItsType(t *testing.T) {
	t.Parallel()
	debug := auth.SourceID(&auth.DebugTokenVerifier{})
	static := auth.SourceID(staticTokens())

	if debug == static || len(debug) != len("configured:")+64 {
		t.Fatalf("got %q and %q", debug, static)
	}
}

func TestDebugTokenVerifierAcceptsWhatValidateAccepts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		verifier *auth.DebugTokenVerifier
		token    string
		want     string
	}{
		{"any token", &auth.DebugTokenVerifier{}, "anything", `{"claims":{"token":"anything"},"client":"debug-client","scopes":[]}`},
		{"blank token", &auth.DebugTokenVerifier{}, " \t", ""},
		{"validated", &auth.DebugTokenVerifier{
			Validate:      func(_ context.Context, token string) bool { return token == "letmein" },
			ClientID:      "tester",
			GrantedScopes: []string{"read"},
		}, "letmein", `{"claims":{"token":"letmein"},"client":"tester","scopes":["read"]}`},
		{"refused", &auth.DebugTokenVerifier{Validate: func(context.Context, string) bool { return false }}, "letmein", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := c.verifier.VerifyToken(t.Context(), c.token)

			if c.want == "" {
				if !errors.Is(err, fastmcp.ErrInvalidToken) {
					t.Fatalf("got %v", err)
				}
				return
			}
			b, _ := json.Marshal(map[string]any{"client": got.ClientID, "scopes": got.Scopes, "claims": got.Claims})
			if err != nil || string(b) != c.want || !got.ExpiresAt.IsZero() {
				t.Fatalf("got %s, %v", b, err)
			}
		})
	}
}
