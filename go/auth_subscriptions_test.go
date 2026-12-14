package fastmcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// sentUpdates records the URI of each resource-updated notification s
// sends, as it sends it, and returns them sorted when called.
func sentUpdates(s *fastmcp.Server) func() []string {
	var mu sync.Mutex
	var sent []string
	s.MCP().AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if params, ok := req.GetParams().(*mcp.ResourceUpdatedNotificationParams); ok {
				mu.Lock()
				sent = append(sent, params.URI)
				mu.Unlock()
			}
			return next(ctx, method, req)
		}
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Sorted(slices.Values(sent))
	}
}

// subscribeAs serves s over HTTP with scopeTokens, connects as token, and
// subscribes to every one of uris.
func subscribeAs(t *testing.T, s *fastmcp.Server, token string, uris ...string) {
	t.Helper()
	acked := listenAcks(s)
	srv := httptest.NewServer(s.Handler(fastmcp.Auth(scopeTokens{})))
	t.Cleanup(srv.Close)
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: srv.URL, MaxRetries: -1, HTTPClient: &http.Client{Transport: withToken{token, ownTransport(t)}},
	}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	for _, uri := range uris {
		if err := cs.Subscribe(t.Context(), &mcp.SubscribeParams{URI: uri}); err != nil {
			t.Fatal(err)
		}
		<-acked
	}
}

type resourceAliases struct{ fastmcp.BaseTransform }

func (resourceAliases) ListResources(_ context.Context, items []*mcp.Resource) ([]*mcp.Resource, error) {
	for _, r := range items {
		if r.URI == "data://original" {
			alias := *r
			alias.URI = "data://alias"
			return append(items, &alias), nil
		}
	}
	return items, nil
}

func TestResourceNotificationsCheckTheSubscribedAlias(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("aliases", quiet(), withTestStateKey())
	fastmcp.AddResource(s, "data://original", helloResource)
	s.AddTransform(resourceAliases{})
	s.Disable(fastmcp.Match{Keys: []string{"resource:data://original@"}})
	sent := sentUpdates(s)
	subscribeAs(t, s, "read", "data://original", "data://alias")
	if err := s.NotifyResourceUpdated(t.Context(), "data://original"); err != nil {
		t.Fatal(err)
	}
	if err := s.NotifyResourceUpdated(t.Context(), "data://alias"); err != nil {
		t.Fatal(err)
	}
	if got := sent(); !slices.Equal(got, []string{"data://alias"}) {
		t.Errorf("sent %q, want only data://alias", got)
	}
}

// subscriptionServers are servers where data://secret is a resource the
// caller with the read scope may not read, and data://public one it may.
var subscriptionServers = map[string]func() *fastmcp.Server{
	"component checks": func() *fastmcp.Server {
		s := fastmcp.New("subscribe", quiet(), withTestStateKey())
		fastmcp.AddResource(s, "data://public", helloResource)
		fastmcp.AddResource(s, "data://secret", helloResource, needsAdmin)
		return s
	},
	"a hidden template": func() *fastmcp.Server {
		s := fastmcp.New("subscribe", quiet(), withTestStateKey())
		fastmcp.AddResource(s, "data://public", helloResource)
		fastmcp.AddResourceTemplate(s, "data://{id}", helloTemplate, needsAdmin)
		return s
	},
	"middleware": func() *fastmcp.Server {
		s := fastmcp.New("subscribe", quiet(), withTestStateKey(),
			fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin"))))
		fastmcp.AddResource(s, "data://public", helloResource)
		fastmcp.AddResource(s, "data://secret", helloResource, fastmcp.Tags("admin"))
		return s
	},
}

func TestUpdatesOfAResourceTheCallerMayNotReadDoNotReachIt(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		token string
		want  []string
	}{
		"another scope": {"read", []string{"data://public"}},
		"the scope":     {"admin", []string{"data://public", "data://secret"}},
	}
	for server, build := range subscriptionServers {
		for name, c := range cases {
			t.Run(server+"/"+name, func(t *testing.T) {
				t.Parallel()
				s := build()
				sent := sentUpdates(s)
				subscribeAs(t, s, c.token, "data://secret", "data://public")

				if err := s.NotifyResourceUpdated(t.Context(), "data://secret"); err != nil {
					t.Fatal(err)
				}
				if err := s.NotifyResourceUpdated(t.Context(), "data://public"); err != nil {
					t.Fatal(err)
				}

				if got := sent(); !slices.Equal(got, c.want) {
					t.Fatalf("got %q", got)
				}
			})
		}
	}
}
