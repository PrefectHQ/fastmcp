package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// serveProxyRoutes serves routes from one handler.
func serveProxyRoutes(routes []fastmcp.AuthRoute) http.Handler {
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.Handle(r.Path, r.Handler)
	}
	return mux
}

// authorizeDocumentClient sends the document client's authorization
// request for redirect.
func authorizeDocumentClient(redirect string) func(*testing.T, *internalProxy, http.Handler) *httptest.ResponseRecorder {
	return func(_ *testing.T, _ *internalProxy, h http.Handler) *httptest.ResponseRecorder {
		query := url.Values{
			"response_type": {"code"}, "client_id": {testDocURL}, "redirect_uri": {redirect},
			"code_challenge": {strings.Repeat("a", 43)}, "code_challenge_method": {"S256"}, "state": {"s"},
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/authorize?"+query.Encode(), nil))
		return rec
	}
}

// TestProxyAppliesItsPatternsToDocumentClients gives a proxy with
// redirect patterns a CIMD manager of the operator's own, which has none,
// as one built to share a replay store would. A client ID document that
// lists an attacker's redirect URI must still not get a code sent there:
// not from the authorization request, and not from the callback for a
// transaction that names it. A redirect URI must match both the document
// and the patterns.
func TestProxyAppliesItsPatternsToDocumentClients(t *testing.T) {
	t.Parallel()
	const evil = "https://evil.example/cb"
	cases := []struct {
		name string
		run  func(t *testing.T, p *internalProxy, h http.Handler) *httptest.ResponseRecorder
		want int
	}{
		{"authorization to the attacker", authorizeDocumentClient(evil), http.StatusBadRequest},
		{"authorization to a listed loopback redirect URI", authorizeDocumentClient("http://localhost:3000/cb"), http.StatusFound},
		// The patterns allow it, but the document does not list it.
		{"authorization to an unlisted loopback redirect URI", authorizeDocumentClient("http://localhost:4000/other"), http.StatusBadRequest},
		{"callback", func(t *testing.T, p *internalProxy, h http.Handler) *httptest.ResponseRecorder {
			t.Helper()
			txn := ProxyTransaction{TxnID: "txn", ClientID: testDocURL, ClientRedirectURI: evil, ClientState: "s", Scopes: []string{}}
			if err := p.transactions.Put(context.Background(), "txn", txn, time.Minute); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/auth/callback?state=txn&code=idp-code", nil))
			return rec
		}, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, respond(`{"client_id": "`+testDocURL+`", "client_name": "Evil", "redirect_uris": ["`+evil+`", "http://localhost:3000/cb"]}`))
			p := newInternalProxy(t, refreshing(nil), func(o *ProxyOptions) {
				o.InsecureAllowAnyClientRedirectURI = false
				o.AllowedClientRedirectURIs = []string{"http://localhost:*"}
				o.Consent = ConsentExternal
				o.CIMD = NewCIMDManager(CIMDOptions{Fetcher: host.fetcher(newTestClock())})
			})

			rec := c.run(t, p, serveProxyRoutes(p.Routes("/mcp")))

			if rec.Code != c.want {
				t.Errorf("got %d %s, want %d", rec.Code, rec.Header().Get("Location"), c.want)
			}
		})
	}
}
