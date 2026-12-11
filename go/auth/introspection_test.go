package auth_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

func TestNewIntrospectionTokenVerifierRefusesInvalidOptions(t *testing.T) {
	t.Parallel()
	endpoint := "https://idp.example.com/introspect"
	cases := []struct {
		name string
		opts auth.IntrospectionOptions
	}{
		{"no endpoint", auth.IntrospectionOptions{}},
		{"unknown auth method", auth.IntrospectionOptions{IntrospectionURL: endpoint, ClientAuthMethod: "private_key_jwt"}},
		{"empty audience", auth.IntrospectionOptions{IntrospectionURL: endpoint, Audience: []string{"a", ""}}},
		{"negative timeout", auth.IntrospectionOptions{IntrospectionURL: endpoint, Timeout: -1}},
		{"negative cache TTL", auth.IntrospectionOptions{IntrospectionURL: endpoint, CacheTTL: -1}},
		{"negative cache size", auth.IntrospectionOptions{IntrospectionURL: endpoint, MaxCacheSize: -1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auth.NewIntrospectionTokenVerifier(c.opts); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

// introspectionVerifier returns a verifier that asks idp about tokens, with
// opts' other settings.
func introspectionVerifier(t *testing.T, idp *authtest.IDP, opts auth.IntrospectionOptions) *auth.IntrospectionTokenVerifier {
	t.Helper()
	opts.IntrospectionURL = idp.IntrospectionURL()
	v, err := auth.NewIntrospectionTokenVerifier(opts)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// activeIDP returns an IDP that knows the active token "opaque".
func activeIDP(t *testing.T) *authtest.IDP {
	t.Helper()
	idp := newIDP(t)
	idp.Activate("opaque", map[string]any{"active": true, "client_id": "client-1", "scope": "read"})
	return idp
}

func TestIntrospectionRefusesTokensWhenTheIDPFails(t *testing.T) {
	t.Parallel()
	// A slow IDP never answers, so any timeout expires; the others answer
	// at once, so the default timeout never does.
	cases := []struct {
		name    string
		fault   authtest.Fault
		timeout time.Duration
	}{
		{"server error", authtest.ServerError, 0},
		{"malformed JSON", authtest.MalformedJSON, 0},
		{"timeout", authtest.Slow, time.Millisecond},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idp := activeIDP(t)
			idp.SetFault(c.fault)
			v := introspectionVerifier(t, idp, auth.IntrospectionOptions{Timeout: c.timeout})

			if _, err := v.VerifyToken(t.Context(), "opaque"); !errors.Is(err, fastmcp.ErrInvalidToken) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestIntrospectionRefusesTokensWhenTheEndpointCannotBeRead(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	redirect := serveBody(t, http.StatusFound, http.Header{"Location": {"https://idp.example.com/introspect"}}, nil)
	large := serveBody(t, http.StatusOK, nil, []byte(`{"active": true, "pad": "`+strings.Repeat("x", 1<<20)+`"}`))
	cases := []struct{ name, endpoint string }{
		{"unreachable", closed.URL},
		{"redirect", redirect},
		{"too large", large},
		{"not a URL", "http://[::1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{IntrospectionURL: c.endpoint})
			if err != nil {
				t.Fatal(err)
			}

			if _, err := v.VerifyToken(t.Context(), "opaque"); !errors.Is(err, fastmcp.ErrInvalidToken) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestIntrospectionRefusesTokensWhenTheIDPRefusesTheServer(t *testing.T) {
	t.Parallel()
	idp := activeIDP(t)
	idp.RequireClient("mcp-server", "s3cret")
	v := introspectionVerifier(t, idp, auth.IntrospectionOptions{ClientID: "mcp-server", ClientSecret: "wrong"})

	if _, err := v.VerifyToken(t.Context(), "opaque"); !errors.Is(err, fastmcp.ErrInvalidToken) {
		t.Fatalf("got %v", err)
	}
}

func TestIntrospectionUsesTheGivenClient(t *testing.T) {
	t.Parallel()
	idp := activeIDP(t)
	var sent atomic.Int32
	transport := ownTransport(t)
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		sent.Add(1)
		return transport.RoundTrip(r)
	})}
	v := introspectionVerifier(t, idp, auth.IntrospectionOptions{HTTPClient: client})

	if _, err := v.VerifyToken(t.Context(), "opaque"); err != nil || sent.Load() != 1 {
		t.Fatalf("got %v after %d requests", err, sent.Load())
	}
}

func TestIntrospectionCachesOnlySuccesses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		token string
		asked int
	}{
		{"opaque", 1},
		{"revoked", 3},
	}
	for _, c := range cases {
		t.Run(c.token, func(t *testing.T) {
			t.Parallel()
			idp := activeIDP(t)
			v := introspectionVerifier(t, idp, auth.IntrospectionOptions{CacheTTL: time.Minute})
			for range 3 {
				_, _ = v.VerifyToken(t.Context(), c.token)
			}

			if got := idp.Requests(idp.IntrospectionURL()); got != c.asked {
				t.Fatalf("asked %d times, want %d", got, c.asked)
			}
		})
	}
}

// TestIntrospectionCountsOnlyTrueAsActive checks that a token is active
// only when the response's active is the JSON boolean true, as RFC 7662
// defines it, even where Python would read the value as true.
func TestIntrospectionCountsOnlyTrueAsActive(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		active any
		ok     bool
	}{
		{"true", true, true},
		{"the string true", "true", false},
		{"the string false", "false", false},
		{"one", 1, false},
		{"an object", map[string]any{"yes": true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			idp.Activate("opaque", map[string]any{"active": tc.active, "client_id": "client-1"})
			v := introspectionVerifier(t, idp, auth.IntrospectionOptions{ClientID: "rs", ClientSecret: "s"})

			_, err := v.VerifyToken(t.Context(), "opaque")

			if (err == nil) != tc.ok {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// TestIntrospectionAcceptsAFarFutureExpiry checks that an exp beyond what
// int64 seconds hold is a far future expiry, as Python reads it.
func TestIntrospectionAcceptsAFarFutureExpiry(t *testing.T) {
	t.Parallel()
	for _, exp := range farFutureExpiries {
		t.Run(fmt.Sprint(exp), func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			idp.Activate("opaque", map[string]any{"active": true, "client_id": "client-1", "exp": exp})
			v := introspectionVerifier(t, idp, auth.IntrospectionOptions{ClientID: "rs", ClientSecret: "s"})

			got, err := v.VerifyToken(t.Context(), "opaque")

			if err != nil || !got.ExpiresAt.After(time.Now().AddDate(1000, 0, 0)) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
