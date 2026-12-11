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

func ExampleNewGoogle() {
	proxy, err := providers.NewGoogle(providers.GoogleOptions{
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
	// Output: [openid]
}

func ExampleGoogleOptions() {
	proxy, err := providers.NewGoogle(providers.GoogleOptions{
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
			// Let the user pick an account; access_type=offline stays.
			ExtraAuthorizeParams: map[string]string{"prompt": "select_account"},
		},
		RequiredScopes: []string{"openid", "email"},
		Verifier:       providers.GoogleVerifierOptions{CacheTTL: 5 * time.Minute},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid https://www.googleapis.com/auth/userinfo.email]
}

// googleAPI stands in for Google's tokeninfo and userinfo endpoints in
// the examples.
func googleAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/userinfo" {
			_, _ = w.Write([]byte(`{"name": "Ada Lovelace"}`))
			return
		}
		_, _ = w.Write([]byte(`{"aud": "notes-server", "sub": "1093", "scope": "openid https://www.googleapis.com/auth/userinfo.email", "expires_in": "3599"}`))
	}))
}

func ExampleGoogleVerifierOptions() {
	api := googleAPI()
	defer api.Close()

	verifier := providers.NewGoogleTokenVerifier(providers.GoogleVerifierOptions{
		RequiredScopes: []string{"email"},
		Audience:       []string{"notes-server"},
		TokenInfoURL:   api.URL + "/tokeninfo",
		UserInfoURL:    api.URL + "/userinfo",
	})
	verified, err := verifier.VerifyToken(context.Background(), "ya29.example")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Claims["name"])
	// Output: 1093 Ada Lovelace
}

func ExampleGoogleTokenVerifier() {
	api := googleAPI()
	defer api.Close()

	verifier := providers.NewGoogleTokenVerifier(providers.GoogleVerifierOptions{
		TokenInfoURL: api.URL + "/tokeninfo",
		UserInfoURL:  api.URL + "/userinfo",
	})
	verified, err := verifier.VerifyToken(context.Background(), "ya29.example")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Scopes)
	// Output: [openid https://www.googleapis.com/auth/userinfo.email]
}

func ExampleNewGoogleTokenVerifier() {
	verifier := providers.NewGoogleTokenVerifier(providers.GoogleVerifierOptions{RequiredScopes: []string{"openid", "profile"}})
	fmt.Println(verifier.RequiredScopes())
	// Output: [openid https://www.googleapis.com/auth/userinfo.profile]
}

func ExampleGoogleTokenVerifier_VerifyToken() {
	api := googleAPI()
	defer api.Close()

	// A token Google issued to another OAuth client is refused.
	verifier := providers.NewGoogleTokenVerifier(providers.GoogleVerifierOptions{
		Audience:     []string{"another-server"},
		TokenInfoURL: api.URL + "/tokeninfo",
		UserInfoURL:  api.URL + "/userinfo",
	})
	_, err := verifier.VerifyToken(context.Background(), "ya29.example")
	fmt.Println(err)
	// Output: fastmcp: invalid token: the Google token was issued to another client
}
