package providers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewWorkOS() {
	proxy, err := providers.NewWorkOS(providers.WorkOSOptions{
		AuthKitDomain: "https://your-app.authkit.app",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
			// WorkOS issues a refresh token only for offline_access.
			ExtraAuthorizeParams: map[string]string{"scope": "openid profile email offline_access"},
		},
		RequiredScopes: []string{"openid", "profile", "email"},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid profile email]
}

func ExampleWorkOSOptions() {
	proxy, err := providers.NewWorkOS(providers.WorkOSOptions{
		// https:// is added to a domain without a scheme.
		AuthKitDomain: "your-app.authkit.app",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
			ValidScopes:          []string{"openid", "profile", "email"},
		},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes(), proxy.ScopesSupported())
	// Output: [] [openid profile email]
}

// authKitDomain stands in for a WorkOS AuthKit domain in the examples.
func authKitDomain() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer workos-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"sub": "user_01H", "email": "alice@example.com", "scope": "openid profile email"}`))
	}))
}

func ExampleWorkOSVerifierOptions() {
	domain := authKitDomain()
	defer domain.Close()

	verifier, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{
		AuthKitDomain:  domain.URL,
		RequiredScopes: []string{"email"},
	})
	if err != nil {
		panic(err)
	}
	verified, err := verifier.VerifyToken(context.Background(), "workos-access-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Scopes)
	// Output: user_01H [openid profile email]
}

func ExampleWorkOSTokenVerifier() {
	domain := authKitDomain()
	defer domain.Close()

	verifier, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{AuthKitDomain: domain.URL})
	if err != nil {
		panic(err)
	}
	verified, err := verifier.VerifyToken(context.Background(), "workos-access-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Claims["email"])
	// Output: alice@example.com
}

func ExampleNewWorkOSTokenVerifier() {
	_, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{})
	fmt.Println(err)
	// Output: providers: WorkOS needs an AuthKitDomain
}

func ExampleWorkOSTokenVerifier_VerifyToken() {
	domain := authKitDomain()
	defer domain.Close()

	verifier, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{AuthKitDomain: domain.URL})
	if err != nil {
		panic(err)
	}
	_, err = verifier.VerifyToken(context.Background(), "revoked-token")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}
