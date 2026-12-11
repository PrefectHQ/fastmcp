package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewDiscord() {
	proxy, err := providers.NewDiscord(providers.DiscordOptions{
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
	// Output: [identify]
}

func ExampleDiscordOptions() {
	proxy, err := providers.NewDiscord(providers.DiscordOptions{
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
		RequiredScopes: []string{"identify", "email"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [identify email]
}

// discordAPI stands in for Discord's API in the examples.
func discordAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"application": {"id": "notes-server"},
			"scopes": ["identify", "email"],
			"expires": "2099-01-01T00:00:00+00:00",
			"user": {"id": "80351110224678912", "username": "nelly"}
		}`))
	}))
}

func ExampleDiscordVerifierOptions() {
	api := discordAPI()
	defer api.Close()

	verifier, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{
		ExpectedClientID: "notes-server",
		RequiredScopes:   []string{"email"},
		APIURL:           api.URL,
	})
	if err != nil {
		panic(err)
	}
	verified, err := verifier.VerifyToken(context.Background(), "discord-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Claims["username"])
	// Output: 80351110224678912 nelly
}

func ExampleDiscordTokenVerifier() {
	api := discordAPI()
	defer api.Close()

	verifier, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{ExpectedClientID: "notes-server", APIURL: api.URL})
	if err != nil {
		panic(err)
	}
	verified, err := verifier.VerifyToken(context.Background(), "discord-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID, verified.Scopes)
	// Output: notes-server [identify email]
}

func ExampleNewDiscordTokenVerifier() {
	_, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{})
	fmt.Println(err)
	// Output: providers: Discord needs an ExpectedClientID
}

func ExampleDiscordTokenVerifier_VerifyToken() {
	api := discordAPI()
	defer api.Close()

	// A token Discord issued to another application is refused.
	verifier, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{ExpectedClientID: "another-app", APIURL: api.URL})
	if err != nil {
		panic(err)
	}
	_, err = verifier.VerifyToken(context.Background(), "discord-token")
	fmt.Println(err)
	// Output: fastmcp: invalid token: the Discord token was issued to another application
}
