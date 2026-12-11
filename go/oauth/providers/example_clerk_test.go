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

func ExampleNewClerk() {
	proxy, err := providers.NewClerk(providers.ClerkOptions{
		Domain: "saving-primate-16.clerk.accounts.dev",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid email profile]
}

func ExampleClerkOptions() {
	proxy, err := providers.NewClerk(providers.ClerkOptions{
		// The Frontend API URL, as the Clerk dashboard shows it.
		Domain: "https://saving-primate-16.clerk.accounts.dev/",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
			ExtraAuthorizeParams: map[string]string{"prompt": "login"},
		},
		RequiredScopes: []string{"openid", "email"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid email]
}

// clerkInstance stands in for a Clerk instance in the examples: its
// introspection endpoint reports one token active, and its userinfo
// endpoint returns a profile.
func clerkInstance() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/oauth/userinfo":
			_, _ = w.Write([]byte(`{"sub": "user_2x", "email": "alice@example.com"}`))
		case r.PostFormValue("token") == "clerk-access-token":
			_, _ = w.Write([]byte(`{"active": true, "sub": "user_2x", "aud": "notes-server", "scope": "openid email profile"}`))
		default:
			_, _ = w.Write([]byte(`{"active": false}`))
		}
	}))
}

func ExampleClerkVerifierOptions() {
	instance := clerkInstance()
	defer instance.Close()

	verifier, err := providers.NewClerkTokenVerifier(providers.ClerkVerifierOptions{
		Domain:         "saving-primate-16.clerk.accounts.dev",
		ClientID:       "notes-server",
		ClientSecret:   "notes-server-secret",
		RequiredScopes: []string{"email"},
		// Sends Clerk's requests to the stand-in.
		HTTPClient: hfStandInClient(instance),
	})
	if err != nil {
		panic(err)
	}
	verified, err := verifier.VerifyToken(context.Background(), "clerk-access-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.ClientID)
	// Output: user_2x notes-server
}

func ExampleClerkTokenVerifier() {
	instance := clerkInstance()
	defer instance.Close()

	verifier, err := providers.NewClerkTokenVerifier(providers.ClerkVerifierOptions{
		Domain:     "saving-primate-16.clerk.accounts.dev",
		HTTPClient: hfStandInClient(instance),
	})
	if err != nil {
		panic(err)
	}
	verified, err := verifier.VerifyToken(context.Background(), "clerk-access-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Claims["email"])
	// Output: alice@example.com
}

func ExampleNewClerkTokenVerifier() {
	_, err := providers.NewClerkTokenVerifier(providers.ClerkVerifierOptions{})
	fmt.Println(err)
	// Output: providers: Clerk needs a Domain
}

func ExampleClerkTokenVerifier_VerifyToken() {
	instance := clerkInstance()
	defer instance.Close()

	verifier, err := providers.NewClerkTokenVerifier(providers.ClerkVerifierOptions{
		Domain:     "saving-primate-16.clerk.accounts.dev",
		HTTPClient: hfStandInClient(instance),
	})
	if err != nil {
		panic(err)
	}
	_, err = verifier.VerifyToken(context.Background(), "revoked-token")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}
