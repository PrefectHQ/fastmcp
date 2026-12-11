package openapi_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestForwardedHeadersPreserveEmptyParameterValues(t *testing.T) {
	t.Parallel()
	doc := strings.Replace(petsDoc, `"parameters": [`, `"parameters": [{"name":"X-Tenant","in":"header","schema":{"type":"string"}},`, 1)
	for _, tc := range []struct {
		name    string
		options []openapi.Option
		wantID  string
	}{
		{"defaults", nil, "123"},
		{"allowlist", []openapi.Option{openapi.WithForwardedHeaders("x-request-id")}, "123"},
		{"empty allowlist", []openapi.Option{openapi.WithForwardedHeaders()}, ""},
		{"disabled", []openapi.Option{openapi.WithoutForwardedHeaders()}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent http.Header
			upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				sent = req.Header.Clone()
				return jsonResponse(req, 200, "{}"), nil
			})
			opts := append([]openapi.Option{openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: upstream})}, tc.options...)
			s, err := openapi.New("Pets", []byte(doc), opts...)
			if err != nil {
				t.Fatal(err)
			}
			handler := s.Handler()
			mcpTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				return rec.Result(), nil
			})
			c, err := client.Connect(t.Context(), client.HTTP("http://localhost/mcp", client.WithHTTPClient(&http.Client{Transport: mcpTransport}), client.WithHeader("X-Tenant", "forwarded"), client.WithHeader("X-Request-ID", "123")))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			text, failed := callText(t, c, "get_pet", map[string]any{"id": "7", "X-Tenant": ""})
			if failed {
				t.Fatal(text)
			}
			if got := sent.Values("X-Tenant"); !slices.Equal(got, []string{""}) {
				t.Errorf("X-Tenant = %q, want one empty value", got)
			}
			if got := sent.Get("X-Request-ID"); got != tc.wantID {
				t.Errorf("X-Request-ID = %q, want %q", got, tc.wantID)
			}
		})
	}
}
