package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewGitHub() {
	proxy, err := providers.NewGitHub(providers.GitHubOptions{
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
	// Output: [user]
}

func ExampleGitHubOptions() {
	proxy, err := providers.NewGitHub(providers.GitHubOptions{
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
		RequiredScopes: []string{"user", "repo"},
		Verifier:       providers.GitHubVerifierOptions{CacheTTL: 5 * time.Minute},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [user repo]
}

// githubAPI stands in for GitHub's API in the examples.
func githubAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/repos" {
			w.Header().Set("X-OAuth-Scopes", "user, repo")
		}
		_, _ = w.Write([]byte(`{"id": 583231, "login": "octocat"}`))
	}))
}

func ExampleGitHubVerifierOptions() {
	api := githubAPI()
	defer api.Close()

	verifier := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{
		RequiredScopes: []string{"repo"},
		// GitHub Enterprise Server's API, here a stand-in.
		APIURL: api.URL,
	})
	verified, err := verifier.VerifyToken(context.Background(), "gho_example")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Claims["login"])
	// Output: 583231 octocat
}

func ExampleGitHubTokenVerifier() {
	api := githubAPI()
	defer api.Close()

	verifier := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{APIURL: api.URL})
	verified, err := verifier.VerifyToken(context.Background(), "gho_example")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Scopes)
	// Output: [user repo]
}

func ExampleNewGitHubTokenVerifier() {
	verifier := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{RequiredScopes: []string{"user:email"}})
	fmt.Println(verifier.RequiredScopes())
	// Output: [user:email]
}

func ExampleGitHubTokenVerifier_VerifyToken() {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer api.Close()

	verifier := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{APIURL: api.URL})
	_, err := verifier.VerifyToken(context.Background(), "gho_revoked")
	fmt.Println(err)
	// Output: fastmcp: invalid token: GitHub answered 401
}
