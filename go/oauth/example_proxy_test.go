package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/encrypted"
	"github.com/prefectlabs/fastmcp-go/store/file"
)

// accounts is the upstream identity provider in the examples.
const accounts = "https://accounts.example.com"

// exampleVerifier verifies the upstream provider's JWTs.
func exampleVerifier() oauth.TokenVerifier {
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:  "https://accounts.example.com/.well-known/jwks.json",
		Issuer:   []string{"https://accounts.example.com"},
		Audience: []string{"https://mcp.example.com/mcp"},
	})
	if err != nil {
		panic(err)
	}
	return verifier
}

func ExampleNewProxy() {
	proxy, err := oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		JWTSigningKey:                 "a long random secret",
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		// Without a consent page, these patterns are what keep a user's
		// code from going to a redirect URI an attacker registered.
		AllowedClientRedirectURIs: []string{"http://localhost:*", "http://127.0.0.1:*", "https://claude.ai/api/mcp/auth_callback"},
		Store:                     store.NewMemory(),
		Consent:                   oauth.ConsentExternal,
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.Issuer())
	// Output: https://mcp.example.com/
}

// exampleProxy is a proxy in front of accounts.example.com.
func exampleProxy() *oauth.Proxy {
	proxy, err := oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamRevocationEndpoint:    accounts + "/oauth/revoke",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		AllowedClientRedirectURIs:     []string{"http://localhost:*"},
		Store:                         store.NewMemory(),
		Consent:                       oauth.ConsentExternal,
	})
	if err != nil {
		panic(err)
	}
	return proxy
}

func ExampleProxy() {
	proxy := exampleProxy()
	// Clients find the proxy through the MCP endpoint's protected
	// resource metadata, which names it as the authorization server.
	fmt.Println(proxy.ResourceURL("/mcp"))
	fmt.Println(proxy.ScopesSupported())
	// Output:
	// https://mcp.example.com/mcp
	// []
}

func ExampleProxy_Routes() {
	for _, route := range exampleProxy().Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server
	// /authorize
	// /token
	// /register
	// /revoke
	// /.well-known/oauth-protected-resource/mcp
	// /auth/callback
}

func ExampleProxy_VerifyToken() {
	proxy := exampleProxy()
	proxy.Routes("/mcp")
	// The upstream provider's own tokens are not the proxy's, so a client
	// cannot present one.
	_, err := proxy.VerifyToken(context.Background(), "an-upstream-access-token")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

func ExampleProxyOptions() {
	// Python FastMCP's default storage: files under its data directory,
	// encrypted with a key derived from the JWT signing key. A Go proxy
	// with the same options reads what a Python proxy wrote. The proxy
	// takes the derived key as it is, so the slow derivation runs once.
	signingKey, err := oauth.DeriveSigningKey(oauth.SigningKeyOptions{JWTSigningKey: "a long random secret"})
	if err != nil {
		panic(err)
	}
	storageKey, err := oauth.DeriveStorageKey(signingKey)
	if err != nil {
		panic(err)
	}
	dir, err := os.MkdirTemp("", "fastmcp")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	files, err := file.New(filepath.Join(dir, "oauth-proxy", oauth.StorageDirName(storageKey)))
	if err != nil {
		panic(err)
	}
	encryptedFiles, err := encrypted.New(files, storageKey)
	if err != nil {
		panic(err)
	}
	_, err = oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		JWTSigningKeyBytes:            signingKey,
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		AllowedClientRedirectURIs:     []string{"http://localhost:*", "https://claude.ai/api/mcp/auth_callback"},
		Store:                         encryptedFiles,
		Consent:                       oauth.ConsentExternal,
	})
	fmt.Println(err)
	// Output: <nil>
}

func ExampleProxyHooks() {
	hooks := oauth.ProxyHooks{
		// A provider that grants scopes under a prefix, which clients do
		// not use.
		TranslateScopesFromIDP: func(scopes []string) []string {
			translated := make([]string, len(scopes))
			for i, scope := range scopes {
				translated[i] = strings.TrimPrefix(scope, "api://my-app/")
			}
			return translated
		},
	}
	fmt.Println(hooks.TranslateScopesFromIDP([]string{"api://my-app/read", "openid"}))
	// Output: [read openid]
}

func ExampleTokenVerifier() {
	// An auth.JWTVerifier is a TokenVerifier, as is any fastmcp.AuthProvider.
	verifier := exampleVerifier()
	_, err := verifier.VerifyToken(context.Background(), "not-a-jwt")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

// consentProxy builds a proxy with consent mode, and returns its error.
func consentProxy(consent oauth.ConsentMode) error {
	_, err := oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		AllowedClientRedirectURIs:     []string{"http://localhost:*"},
		Store:                         store.NewMemory(),
		Consent:                       consent,
		Logger:                        slog.New(slog.DiscardHandler),
	})
	return err
}

func ExampleConsentMode() {
	fmt.Println(consentProxy(oauth.ConsentExternal))
	// Output: <nil>
}

func ExampleConsentRequired() {
	// The zero value; this version has no consent page to show.
	fmt.Println(consentProxy(oauth.ConsentRequired))
	// Output: oauth: the consent page is not available in this version; set Consent to ConsentDisabled or ConsentExternal
}

func ExampleConsentRemember() {
	fmt.Println(consentProxy(oauth.ConsentRemember) != nil)
	// Output: true
}

func ExampleConsentExternal() {
	// The upstream provider, or a page in front of the proxy, asks the
	// user.
	fmt.Println(consentProxy(oauth.ConsentExternal))
	// Output: <nil>
}

func ExampleConsentDisabled() {
	// For local development only: any registered client gets tokens for
	// a user who once authorized the upstream app, without asking.
	fmt.Println(consentProxy(oauth.ConsentDisabled))
	// Output: <nil>
}

func ExampleProxyTransaction() {
	hooks := oauth.ProxyHooks{
		// A provider that wants the client's own ID passed through.
		BuildUpstreamAuthorizeURL: func(txn oauth.ProxyTransaction, build func(oauth.ProxyTransaction) string) string {
			return build(txn) + "&login_hint=" + txn.ClientID
		},
	}
	txn := oauth.ProxyTransaction{TxnID: "txn", ClientID: "client-1", Scopes: []string{"read"}}
	build := func(txn oauth.ProxyTransaction) string {
		return "https://accounts.example.com/authorize?state=" + txn.TxnID
	}
	fmt.Println(hooks.BuildUpstreamAuthorizeURL(txn, build))
	// Output: https://accounts.example.com/authorize?state=txn&login_hint=client-1
}

func ExampleUpstreamTokenSet() {
	hooks := oauth.ProxyHooks{
		// Verify the OIDC ID token in place of an opaque access token.
		VerificationToken: func(set *oauth.UpstreamTokenSet) string {
			token, _ := set.RawTokenData["id_token"].(string)
			return token
		},
		AlternateVerification: true,
	}
	set := &oauth.UpstreamTokenSet{AccessToken: "opaque", RawTokenData: map[string]any{"id_token": "eyJ..."}}
	fmt.Println(hooks.VerificationToken(set))
	// Output: eyJ...
}
