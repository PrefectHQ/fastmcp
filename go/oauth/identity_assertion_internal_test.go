package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

func TestIdentityAssertionNeedsRoutes(t *testing.T) {
	t.Parallel()
	p, err := NewProxy(ProxyOptions{ //nolint:gosec // G101: a test secret.
		UpstreamAuthorizationEndpoint: "https://idp.example/authorize",
		UpstreamTokenEndpoint:         "https://idp.example/token",
		UpstreamClientID:              "upstream-client",
		UpstreamClientSecret:          "secret",
		TokenVerifier:                 &scriptVerifier{answers: map[string]string{}},
		BaseURL:                       "http://localhost:8000",
		Store:                         store.NewMemory(),
		IdentityAssertion:             &IdentityAssertion{TrustedIssuers: []string{"https://idp.example"}},
		Logger:                        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&proxyBackend{p: p}).ExchangeIdentityAssertion(t.Context(), &Client{ClientID: "c"}, IdentityAssertionParams{Assertion: "a"})
	if !errors.Is(err, errNoRoutes) {
		t.Errorf("ExchangeIdentityAssertion = %v, want errNoRoutes", err)
	}
}

// A configuration that NewProxy's checks would refuse fails when the
// issuer's verifier is built, and the issuer is then refused.
func TestIdentityAssertionRefusesAnIssuerWhoseVerifierFails(t *testing.T) {
	t.Parallel()
	config := IdentityAssertion{TrustedIssuers: []string{"https://idp.example"}, JWKSURIs: map[string]string{"https://idp.example": "https://idp.example/jwks"}, Algorithm: "HS256"}
	v := newAssertionValidator(config, "http://localhost:8000/", store.NewMemory(), time.Now, slog.New(slog.DiscardHandler))
	if _, err := v.verifier(t.Context(), "https://idp.example", v.issuers["https://idp.example"]); !errors.Is(err, errAssertion) {
		t.Errorf("verifier = %v, want a refusal", err)
	}
}

// A request that ends while the issuer's discovery document is fetched
// does not put the issuer in backoff.
func TestIdentityAssertionDiscoveryOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize", "token_endpoint": srv.URL + "/token",
			"jwks_uri": srv.URL + "/jwks", "response_types_supported": []string{"code"},
			"subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	}))
	defer srv.Close()
	config := IdentityAssertion{TrustedIssuers: []string{srv.URL}, HTTPClient: srv.Client()}
	v := newAssertionValidator(config, "http://localhost:8000/", store.NewMemory(), time.Now, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := v.verifier(ctx, srv.URL, v.issuers[srv.URL]); err != nil {
		t.Errorf("verifier = %v", err)
	}
}
