package oauth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestTheRoutesOfAProxyRefuseABodyOverTheServersLimitWith413(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	s := fastmcp.New("web", fastmcp.WithLogger(quiet), fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))))
	routes, err := s.Routes(fastmcp.Auth(f.proxy), fastmcp.MaxRequestBodyBytes(16))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ path, contentType, body string }{
		"register": {"/register", "application/json", `{"redirect_uris": ["https://client.example/cb"]}`},
		"token":    {"/token", "application/x-www-form-urlencoded", "grant_type=authorization_code&code=abcdefgh"},
		"revoke":   {"/revoke", "application/x-www-form-urlencoded", "token=abcdefghijklmnop"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost:8000"+c.path, strings.NewReader(c.body))
			req.Header.Set("Content-Type", c.contentType)
			rec := httptest.NewRecorder()

			routes.ServeHTTP(rec, req)

			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("got %d %q", rec.Code, rec.Body)
			}
		})
	}
}
