package otel_test

import (
	"maps"
	"net/http/httptest"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// The network.* attributes of each transport, as Python FastMCP sets them:
// tcp and the HTTP version over HTTP, pipe over stdio, and none in memory.
func TestServerSpansCarryTheTransport(t *testing.T) {
	t.Parallel()
	want := map[string]map[string]any{
		"memory": {},
		"stdio":  {"network.transport": "pipe"},
		"http":   {"network.transport": "tcp", "network.protocol.name": "http", "network.protocol.version": "1.1"},
	}
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			c := tr.Connect(t, newServer(r))
			if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
				t.Fatal(err)
			}

			got := map[string]any{}
			for k, v := range attrs(r.named(t, "tools/call greet").Attributes) {
				if k == "network.transport" || k == "network.protocol.name" || k == "network.protocol.version" {
					got[k] = v
				}
			}

			if !maps.Equal(got, want[tr.Name]) {
				t.Errorf("network attributes = %v, want %v", got, want[tr.Name])
			}
		})
	}
}

// The enduser.* attributes of Python FastMCP's TestAuthAttributesOnSpans:
// the token's subject, or else its client, and its scopes, when it has any.
func TestServerSpansCarryTheUser(t *testing.T) {
	t.Parallel()
	tests := []struct {
		token string
		want  map[string]any
	}{
		{"with-subject", map[string]any{"enduser.id": "user-1", "enduser.scope": "read write"}},
		{"client-only", map[string]any{"enduser.id": "client-2"}},
		{"nameless", map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.token, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			s := newServer(r, fastmcp.WithAuth(&auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
				"with-subject": {ClientID: "client-1", Subject: "user-1", Scopes: []string{"read", "write"}},
				"client-only":  {ClientID: "client-2"},
				"nameless":     {},
			}}))
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)
			c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(web.Client()), client.WithBearerToken(tt.token)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
				t.Fatal(err)
			}

			got := map[string]any{}
			for k, v := range attrs(r.named(t, "tools/call greet").Attributes) {
				if k == "enduser.id" || k == "enduser.scope" {
					got[k] = v
				}
			}

			if !maps.Equal(got, tt.want) {
				t.Errorf("user attributes = %v, want %v", got, tt.want)
			}
		})
	}
}
