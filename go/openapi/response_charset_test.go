package openapi_test

import (
	"net/http"
	"testing"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestResourceDecodesUpstreamTextCharset(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp := jsonResponse(r, 200, "r\xe9sum\xe9")
		resp.Header.Set("Content-Type", "text/plain; charset=iso-8859-1")
		return resp, nil
	})
	s := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: rt}),
		openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	res, err := fastmcptest.Connect(t, s).ReadResource(t.Context(), "resource://get_pet/7")
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Contents[0].Text; got != "résumé" {
		t.Fatalf("resource returned %q, want résumé", got)
	}
}
