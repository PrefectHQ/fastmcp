package fastmcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPythonJSONStringEscapesAsJSONDumps(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"Required scope: read", `"Required scope: read"`},
		{`say "hi" \ now`, `"say \"hi\" \\ now"`},
		{"\n\r\t\b\f\x01\x7f", `"\n\r\t\b\f\u0001\u007f"`},
		{"Zürich", `"Z\u00fcrich"`},
		{"note 🗒", `"note \ud83d\uddd2"`},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			t.Parallel()
			if got := pythonJSONString(c.in); got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

// quoteScopes is a provider whose required scope holds a quote and a
// backslash, and that accepts any token without granting it.
type quoteScopes struct{ BaseAuthProvider }

func (quoteScopes) VerifyToken(context.Context, string) (*VerifiedToken, error) {
	return &VerifiedToken{}, nil
}

// TestChallengesQuoteScopes checks that a scope cannot add parameters to a
// challenge: its quotes and backslashes are escaped as RFC 9110's
// quoted-pair.
func TestChallengesQuoteScopes(t *testing.T) {
	t.Parallel()
	provider := quoteScopes{BaseAuthProvider{Scopes: []string{`read", error="injected\`}}}
	h := newBearer(provider, "", http.NotFoundHandler())
	cases := []struct {
		name, authorization, want string
	}{
		{"no token", "", `Bearer scope="read\", error=\"injected\\"`},
		{
			"a token without the scope", "Bearer t",
			`Bearer error="insufficient_scope", error_description="Required scope: read\", error=\"injected\\", scope="read\", error=\"injected\\"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil)
			if tc.authorization != "" {
				req.Header.Set("Authorization", tc.authorization)
			}
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, req)

			if got := rec.Header().Get("WWW-Authenticate"); got != tc.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}
