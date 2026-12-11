package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// newGateway serves s at its root, and answers 401 to a request whose
// Authorization header is not want.
func newGateway(s *fastmcp.Server, want string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.Handler().ServeHTTP(w, r)
	}))
}

func ExampleWithBearerToken() {
	web := newGateway(fastmcp.New("notes"), "Bearer s3cret")

	ctx := context.Background()
	_, err := client.Connect(ctx, client.HTTP(web.URL))
	fmt.Println("without a token:", err != nil)

	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithBearerToken("s3cret")))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("with a token:", c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output:
	// without a token: true
	// with a token: notes
}

func ExampleWithHeader() {
	// A gateway that routes by a header, and answers 401 without it.
	s := fastmcp.New("notes")
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Tenant") != "acme" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.Handler().ServeHTTP(w, r)
	}))

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHeader("X-Tenant", "acme")))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}

// tokenHandler is an OAuth handler with a token it already holds. A real
// one, such as the SDK's auth.AuthorizationCodeHandler, runs the OAuth flow
// when the server answers 401.
type tokenHandler struct{ token string }

func (h tokenHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: h.token, TokenType: "Bearer"}), nil
}

func (h tokenHandler) Authorize(context.Context, *http.Request, *http.Response) error {
	return fmt.Errorf("the token %q was refused", h.token)
}

var _ auth.OAuthHandler = tokenHandler{}

func ExampleWithOAuth() {
	web := newGateway(fastmcp.New("notes"), "Bearer from-oauth")

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithOAuth(tokenHandler{token: "from-oauth"})))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}

func ExampleWithTransport() {
	web := httptest.NewServer(fastmcp.New("notes").Handler())

	// DisableStandaloneSSE leaves out the stream for server-initiated
	// messages, for a server or proxy that cannot serve it.
	noStream := client.WithTransport(func(t *mcp.StreamableClientTransport) { t.DisableStandaloneSSE = true })

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL, noStream))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}

func ExampleErrReservedHeader() {
	// The client sets Mcp-Session-Id itself.
	_, err := client.Connect(context.Background(), client.HTTP("http://127.0.0.1:1/mcp",
		client.WithHeader("Mcp-Session-Id", "mine")))
	fmt.Println(errors.Is(err, client.ErrReservedHeader))
	// Output: true
}
