package openapi_test

import (
	"math"
	"net/http"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestResponseExactlyAtTheLimit(t *testing.T) {
	t.Parallel()
	const body = `{"name":"Rex"}`
	for _, limit := range []int64{int64(len(body)), math.MaxInt64} {
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(r, 200, body), nil
		})
		server := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: rt}), openapi.WithMaxResponseSize(limit))
		text, failed := callText(t, fastmcptest.Connect(t, server), "get_pet", map[string]any{"id": "1"})
		if failed || text != body {
			t.Errorf("response limit %d returned %q, failed %t", limit, text, failed)
		}
	}
}

func TestHiddenOperationAnswersLikeAnUnknownTool(t *testing.T) {
	t.Parallel()
	unknown := fastmcptest.Connect(t, fastmcp.New("empty"))
	args := map[string]any{"id": "1"}
	_, want := unknown.CallToolRaw(t.Context(), "get_pet", args)
	if want == nil {
		t.Fatal("unknown tool succeeded")
	}
	excluded := petsServer(t, "http://pets.test", openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.Exclude}))
	disabled := petsServer(t, "http://pets.test")
	disabled.Disable(fastmcp.Match{Names: []string{"get_pet"}})
	for name, server := range map[string]*fastmcp.Server{"excluded": excluded, "disabled": disabled} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, server)
			listed, err := c.ListTools(t.Context())
			if err != nil || len(listed) != 0 {
				t.Fatalf("listed tools = %v, error = %v", listed, err)
			}
			_, got := c.CallToolRaw(t.Context(), "get_pet", args)
			if got == nil || got.Error() != want.Error() {
				t.Fatalf("call error = %v, want %v", got, want)
			}
		})
	}
}

func TestDisabledResourceAnswersLikeAnUnknownURI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, uri string
		kind      openapi.ComponentType
	}{
		{"fixed", "resource://get_pet", openapi.Resource}, {"template", "resource://get_pet/7", openapi.ResourceTemplate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := petsServer(t, "http://pets.test", openapi.WithRouteMaps(openapi.RouteMap{Type: tc.kind}))
			server.Disable(fastmcp.Match{Names: []string{"get_pet"}})
			c := fastmcptest.Connect(t, server)
			empty := fastmcptest.Connect(t, fastmcp.New("empty"))
			_, want := empty.ReadResource(t.Context(), tc.uri)
			_, got := c.ReadResource(t.Context(), tc.uri)
			if want == nil || got == nil || got.Error() != want.Error() {
				t.Fatalf("read error = %v, want %v", got, want)
			}
			resources, err := c.ListResources(t.Context())
			if err != nil || len(resources) != 0 {
				t.Fatalf("resources = %v, error = %v", resources, err)
			}
			templates, err := c.ListResourceTemplates(t.Context())
			if err != nil || len(templates) != 0 {
				t.Fatalf("templates = %v, error = %v", templates, err)
			}
		})
	}
}

func TestRateLimitKeepsItsRetryMessageWhenTheBodyIsTooLarge(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(r, http.StatusTooManyRequests, "busy"), nil
	})
	s := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: rt}), openapi.WithMaxResponseSize(2))
	text, failed := callText(t, fastmcptest.Connect(t, s), "get_pet", map[string]string{"id": "7"})
	if !failed || text != "Rate limited by upstream API, please retry later" {
		t.Fatalf("rate limit returned %q, failed %t", text, failed)
	}
}
