package providers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

// hfStandInClient returns a client that sends every request to srv,
// whatever its host, for examples of verifiers whose provider URLs are
// fixed.
func hfStandInClient(srv *httptest.Server) *http.Client {
	target, _ := url.Parse(srv.URL)
	return &http.Client{Transport: opaqueRewrite(func(u *url.URL) { u.Scheme, u.Host = target.Scheme, target.Host })}
}

func ExampleNewHuggingFace() {
	proxy, err := providers.NewHuggingFace(providers.HuggingFaceOptions{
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
	// Output: [openid profile]
}

func ExampleHuggingFaceOptions() {
	proxy, err := providers.NewHuggingFace(providers.HuggingFaceOptions{
		Proxy: oauth.ProxyOptions{
			// A public PKCE app has no secret, so the proxy needs a key of
			// its own to sign its tokens.
			UpstreamClientID:   "notes-server",
			JWTSigningKeyBytes: []byte("2xoTorDFH12mTI5ip81htH7vx4LuwGHGDy7uSig-WvA="),
			BaseURL:            "http://localhost:8000",
			Store:              store.NewMemory(),
			// Asks the user to grant access to an organization.
			ExtraAuthorizeParams: map[string]string{"orgIds": "your-org-id"},
		},
		RequiredScopes: []string{"openid", "profile", "inference-api"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid profile inference-api]
}

// huggingFaceHub stands in for Hugging Face's userinfo and whoami
// endpoints in the examples.
func huggingFaceHub() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer hf_oauth_token":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/oauth/userinfo":
			_, _ = w.Write([]byte(`{"sub": "6489ab", "preferred_username": "alice"}`))
		default:
			_, _ = w.Write([]byte(`{"auth": {"accessToken": {"scopes": [{"name": "inference-api"}]}}}`))
		}
	}))
}

func ExampleHuggingFaceVerifierOptions() {
	hub := huggingFaceHub()
	defer hub.Close()

	verifier := providers.NewHuggingFaceTokenVerifier(providers.HuggingFaceVerifierOptions{
		RequiredScopes: []string{"inference-api"},
		// Sends Hugging Face's requests to the stand-in.
		HTTPClient: hfStandInClient(hub),
	})
	verified, err := verifier.VerifyToken(context.Background(), "hf_oauth_token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Scopes)
	// Output: 6489ab [inference-api]
}

func ExampleHuggingFaceTokenVerifier() {
	hub := huggingFaceHub()
	defer hub.Close()

	verifier := providers.NewHuggingFaceTokenVerifier(providers.HuggingFaceVerifierOptions{HTTPClient: hfStandInClient(hub)})
	verified, err := verifier.VerifyToken(context.Background(), "hf_oauth_token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Claims["preferred_username"])
	// Output: alice
}

func ExampleNewHuggingFaceTokenVerifier() {
	verifier := providers.NewHuggingFaceTokenVerifier(providers.HuggingFaceVerifierOptions{RequiredScopes: []string{"read-repos"}})
	fmt.Println(verifier.RequiredScopes())
	// Output: [read-repos]
}

func ExampleHuggingFaceTokenVerifier_VerifyToken() {
	hub := huggingFaceHub()
	defer hub.Close()

	verifier := providers.NewHuggingFaceTokenVerifier(providers.HuggingFaceVerifierOptions{HTTPClient: hfStandInClient(hub)})
	_, err := verifier.VerifyToken(context.Background(), "revoked-token")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}
