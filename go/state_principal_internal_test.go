package fastmcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// as returns a context whose request has token, or none when token is
// nil.
func as(ctx context.Context, token *VerifiedToken) context.Context {
	if token == nil {
		return ctx
	}
	return withAccessToken(ctx, token)
}

func person(client, issuer, subject string) *VerifiedToken {
	return &VerifiedToken{ClientID: client, Subject: subject, Claims: map[string]any{"iss": issuer}}
}

func TestRequestStateIsBoundToTheCaller(t *testing.T) {
	t.Parallel()
	alice := person("app", "https://a.example", "alice")
	cases := map[string]struct {
		sealedFor, retriedBy *VerifiedToken
		accepted             bool
	}{
		"the same caller":           {alice, person("app", "https://a.example", "alice"), true},
		"no token either time":      {nil, nil, true},
		"another subject":           {alice, person("app", "https://a.example", "bob"), false},
		"another issuer":            {alice, person("app", "https://b.example", "alice"), false},
		"another client":            {alice, person("other", "https://a.example", "alice"), false},
		"a token, then none":        {alice, nil, false},
		"no token, then one":        {nil, alice, false},
		"no subject, then one":      {person("app", "https://a.example", ""), alice, false},
		"no subject either time":    {person("app", "", ""), &VerifiedToken{ClientID: "app"}, false},
		"no issuer claim each time": {&VerifiedToken{ClientID: "app"}, &VerifiedToken{ClientID: "app"}, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := New("notes", WithStateKey(testSecret))
			sealed := boundToCaller(as(t.Context(), tc.sealedFor), deleteCall(`{"id":"7"}`))
			state := s.seal(sealed, nil, nil)

			_, _, err := begin(as(t.Context(), tc.retriedBy), s, &mcp.CallToolRequest{}, deleteCall(`{"id":"7"}`), nil, state)

			if accepted := err == nil; accepted != tc.accepted {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// TestPrincipalIsPythonsCompactJSON pins the principal to the string
// Python's json.dumps(principal_components(token), separators=(",", ":"))
// writes, which sessions key on.
func TestPrincipalIsPythonsCompactJSON(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		token *VerifiedToken
		want  string
	}{
		"every part":           {person("app", "https://a.example", "alice"), `["app","https://a.example","alice"]`},
		"no issuer claim":      {&VerifiedToken{ClientID: "app", Subject: "alice"}, `["app",null,"alice"]`},
		"a null issuer":        {&VerifiedToken{ClientID: "app", Claims: map[string]any{"iss": nil}}, `["app",null,null]`},
		"a number issuer":      {&VerifiedToken{ClientID: "app", Claims: map[string]any{"iss": json.Number("7")}}, `["app","7",null]`},
		"non-ASCII":            {&VerifiedToken{ClientID: "app", Subject: "zoë"}, `["app",null,"zo\u00eb"]`},
		"characters to escape": {&VerifiedToken{ClientID: `a"b`, Subject: "<x>"}, `["a\"b",null,"<x>"]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := principalOf(withAccessToken(t.Context(), tc.token))
			if !ok || got != tc.want {
				t.Fatalf("got %s, %v", got, ok)
			}
		})
	}
}

func TestNoTokenHasNoPrincipal(t *testing.T) {
	t.Parallel()
	if got, ok := principalOf(t.Context()); ok || got != "" {
		t.Fatalf("got %q, %v", got, ok)
	}
}
