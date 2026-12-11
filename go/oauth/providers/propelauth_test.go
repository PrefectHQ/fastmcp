package providers_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func propelAuthProvider(t *testing.T, authServer *vendorIDP, mutate ...func(*providers.PropelAuthOptions)) *routeServer {
	t.Helper()
	authServer.RequireClient("notes-server", "notes-server-secret")
	opts := providers.PropelAuthOptions{
		AuthURL:                   authServer.Base + "/",
		IntrospectionClientID:     "notes-server",
		IntrospectionClientSecret: "notes-server-secret",
		BaseURL:                   "http://localhost:8000",
	}
	for _, m := range mutate {
		m(&opts)
	}
	provider, err := providers.NewPropelAuth(opts)
	if err != nil {
		t.Fatal(err)
	}
	return newRouteServer(t, provider)
}

func TestPropelAuthIntrospects(t *testing.T) {
	t.Parallel()
	resource := "https://api.example.com/mcp"
	cases := []struct {
		name     string
		resource string
		required []string
		response map[string]any
		want     string
	}{
		{"active", "", nil, map[string]any{"active": true, "sub": "alice", "aud": "anything"}, "alice"},
		{"inactive", "", nil, map[string]any{"active": false, "sub": "alice"}, "refused"},
		{"required scope", "", []string{"read:user_data"}, map[string]any{"active": true, "sub": "alice", "scope": "read:user_data"}, "alice"},
		{"missing scope", "", []string{"write:user_data"}, map[string]any{"active": true, "sub": "alice", "scope": "read:user_data"}, "refused"},
		{"audience is the resource", resource, nil, map[string]any{"active": true, "sub": "alice", "aud": resource}, "alice"},
		{"audience is another", resource, nil, map[string]any{"active": true, "sub": "alice", "aud": "https://other.example.com/mcp"}, "refused"},
		{"audience list naming the resource", resource, nil, map[string]any{"active": true, "sub": "alice", "aud": []any{resource}}, "refused"},
		{"no audience", resource, nil, map[string]any{"active": true, "sub": "alice"}, "refused"},
		{"inactive with a resource", resource, nil, map[string]any{"active": false}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			authServer := newVendorIDP(t, "propelauth")
			authServer.Activate("opaque-token", c.response)
			s := propelAuthProvider(t, authServer, func(o *providers.PropelAuthOptions) {
				o.Resource, o.RequiredScopes = c.resource, c.required
			})
			if got := verify(s.provider, "opaque-token"); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestPropelAuthWrongCredentials(t *testing.T) {
	t.Parallel()
	authServer := newVendorIDP(t, "propelauth")
	authServer.Activate("opaque-token", map[string]any{"active": true, "sub": "alice"})
	s := propelAuthProvider(t, authServer, func(o *providers.PropelAuthOptions) { o.IntrospectionClientSecret = "wrong" })
	if got := verify(s.provider, "opaque-token"); got != "refused" {
		t.Errorf("verify = %q", got)
	}
}

func TestPropelAuthOverrides(t *testing.T) {
	t.Parallel()
	authServer := newVendorIDP(t, "propelauth")
	authServer.Activate("opaque-token", map[string]any{"active": true, "sub": "alice", "exp": float64(time.Now().Add(time.Hour).Unix())})
	counting := &propelAuthCountingTransport{}
	s := propelAuthProvider(t, authServer, func(o *providers.PropelAuthOptions) {
		o.TokenIntrospectionOverrides = providers.PropelAuthTokenIntrospectionOverrides{
			Timeout:    5 * time.Second,
			CacheTTL:   time.Minute,
			HTTPClient: &http.Client{Transport: counting},
		}
	})
	for range 3 {
		if got := verify(s.provider, "opaque-token"); got != "alice" {
			t.Fatalf("verify = %q", got)
		}
	}
	if counting.count() != 1 {
		t.Errorf("introspection requests = %d, want 1", counting.count())
	}
}

func TestPropelAuthRefusesBadOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts providers.PropelAuthOptions
		want string
	}{
		{"no auth URL", providers.PropelAuthOptions{BaseURL: "http://localhost:8000"}, "AuthURL"},
		{"negative timeout", providers.PropelAuthOptions{AuthURL: "https://auth.example.com", BaseURL: "http://localhost:8000", TokenIntrospectionOverrides: providers.PropelAuthTokenIntrospectionOverrides{Timeout: -1}}, "negative"},
		{"no base URL", providers.PropelAuthOptions{AuthURL: "https://auth.example.com"}, "BaseURL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := providers.NewPropelAuth(c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

func TestPropelAuthMetadata(t *testing.T) {
	t.Parallel()
	authServer := newVendorIDP(t, "propelauth")
	s := propelAuthProvider(t, authServer, func(o *providers.PropelAuthOptions) {
		o.RequiredScopes = []string{"read:user_data"}
		o.ScopesSupported = []string{"read:user_data", "write:user_data"}
	})
	metadata := s.getJSON("/.well-known/oauth-protected-resource/mcp")
	if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{authServer.Issuer}) {
		t.Errorf("authorization_servers = %v, want %s", got, authServer.Issuer)
	}
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, []string{"read:user_data", "write:user_data"}) {
		t.Errorf("scopes_supported = %v", got)
	}
	if forwarded := s.getJSON("/.well-known/oauth-authorization-server"); forwarded["introspection_endpoint"] != authServer.Issuer+"/introspect" {
		t.Errorf("forwarded metadata = %v", forwarded)
	}
}

// propelAuthCountingTransport counts the requests it sends.
type propelAuthCountingTransport struct {
	mu       sync.Mutex
	requests int
}

func (c *propelAuthCountingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.requests++
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

func (c *propelAuthCountingTransport) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests
}
