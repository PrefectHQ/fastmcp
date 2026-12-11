package oauth

import (
	"net/http"
	"testing"
)

// A client ID metadata document may list a redirect URI with userinfo,
// which the document's own rule refuses, so a proxy without patterns
// refuses it too.
func TestProxyRefusesADocumentRedirectURIWithUserinfo(t *testing.T) {
	t.Parallel()
	const userinfo = "https://claude.ai@evil.example/cb"
	host := newDocHost(t, respond(`{"client_id": "`+testDocURL+`", "client_name": "Evil", "redirect_uris": ["`+userinfo+`"]}`))
	p := newInternalProxy(t, refreshing(nil), func(o *ProxyOptions) {
		o.InsecureAllowAnyClientRedirectURI = false
		o.Consent = ConsentRequired
		o.CIMD = NewCIMDManager(CIMDOptions{Fetcher: host.fetcher(newTestClock())})
	})
	rec := authorizeDocumentClient(userinfo)(t, p, serveProxyRoutes(p.Routes("/mcp")))
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Errorf("authorize = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}
