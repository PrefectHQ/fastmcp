package oauth_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// rememberFixture is a proxy in ConsentRemember mode.
func rememberFixture(t *testing.T) *proxyFixture {
	t.Helper()
	return consentFixture(t, func(o *oauth.ProxyOptions) { o.Consent = oauth.ConsentRemember })
}

func TestRememberedApprovalSkipsThePage(t *testing.T) {
	t.Parallel()
	f := rememberFixture(t)
	b := newBrowser(f)
	clientID := f.registerClient()
	b.approve(clientID)
	rec := b.do(http.MethodGet, b.start(clientID), nil)
	upstream, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || !strings.HasPrefix(upstream.String(), f.opts.UpstreamAuthorizationEndpoint) {
		t.Fatalf("remembered consent = %d %s", rec.Code, upstream)
	}
	// The silent approval binds this browser as a clicked one does.
	callback := b.do(http.MethodGet, f.callbackFor(upstream), nil)
	location, _ := url.Parse(callback.Header().Get("Location"))
	if callback.Code != http.StatusFound || location.Query().Get("code") == "" {
		t.Errorf("callback = %d %s", callback.Code, callback.Body.String())
	}
}

func TestRememberedDenialAnswersAtOnce(t *testing.T) {
	t.Parallel()
	f := rememberFixture(t)
	b := newBrowser(f)
	clientID := f.registerClient()
	b.submit(b.render(b.start(clientID)), "deny")
	rec := b.do(http.MethodGet, b.start(clientID), nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || location.Query().Get("error") != "access_denied" || location.Query().Get("iss") == "" {
		t.Errorf("remembered denial = %d %s", rec.Code, location)
	}
}

// A remembered approval applies only to what the page showed, and only
// to a navigation the user or the proxy's own site started.
func TestRememberedApprovalAsksAgain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		again func(b *browser, clientID string) string
	}{
		{"from another site", func(b *browser, clientID string) string {
			b.site = "cross-site"
			return b.start(clientID)
		}},
		{"from a browser that does not say", func(b *browser, clientID string) string {
			b.site = ""
			return b.start(clientID)
		}},
		{"for more scopes", func(b *browser, clientID string) string {
			return b.startScoped(clientID, "read")
		}},
		{"for another redirect URI", func(b *browser, clientID string) string {
			return b.startTo(clientID, testRedirect+"/other")
		}},
		{"with a forged approval", func(b *browser, clientID string) string {
			for _, name := range b.cookieNames("__MCP_APPROVED_CLIENTS") {
				b.jar.SetCookies(b.base, []*http.Cookie{{Name: name, Value: "WyJ4Il0=." + strings.Repeat("A", 44), Path: "/"}}) //nolint:gosec // G124: a forged cookie.
			}
			return b.start(clientID)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := rememberFixture(t)
			b := newBrowser(f)
			clientID := f.register(`{"redirect_uris": ["` + testRedirect + `", "` + testRedirect + `/other"], "scope": "read"}`)
			b.approve(clientID)
			if rec := b.do(http.MethodGet, c.again(b, clientID), nil); rec.Code != http.StatusOK {
				t.Errorf("second authorization = %d %q, want the page", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

func TestRememberedDecisionsAreBounded(t *testing.T) {
	t.Parallel()
	f := rememberFixture(t)
	b := newBrowser(f)
	scopes := make([]string, 26)
	for i := range scopes {
		scopes[i] = "s" + strconv.Itoa(i)
	}
	clientID := f.register(`{"redirect_uris": ["` + testRedirect + `"], "scope": "` + strings.Join(scopes, " ") + `"}`)
	for i := range 26 {
		b.submit(b.render(b.startScoped(clientID, "s"+strconv.Itoa(i))), "approve")
	}
	value := b.cookie("__MCP_APPROVED_CLIENTS")
	payload, err := base64.StdEncoding.DecodeString(value[:strings.LastIndexByte(value, '.')])
	var keys []string
	if err != nil || json.Unmarshal(payload, &keys) != nil || len(keys) != 25 {
		t.Errorf("remembered approvals = %q, want 25", payload)
	}
}

func TestConsentRequiredIgnoresARememberedApproval(t *testing.T) {
	t.Parallel()
	remembering := rememberFixture(t)
	b := newBrowser(remembering)
	clientID := remembering.registerClient()
	b.approve(clientID)
	// The same browser, at a proxy with the same key and store that
	// always asks.
	always := consentFixture(t, func(o *oauth.ProxyOptions) { o.Store = remembering.store })
	b.f = always
	if rec := b.do(http.MethodGet, b.start(clientID), nil); rec.Code != http.StatusOK {
		t.Errorf("authorization = %d, want the page", rec.Code)
	}
}
