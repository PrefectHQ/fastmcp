package oauth_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// consentFixture is a proxy that shows the consent page, with patterns
// left nil, which the page makes safe.
func consentFixture(t *testing.T, mutate ...func(*oauth.ProxyOptions)) *proxyFixture {
	t.Helper()
	return newProxyFixture(t, append([]func(*oauth.ProxyOptions){func(o *oauth.ProxyOptions) {
		o.Consent = oauth.ConsentRequired
		o.InsecureAllowAnyClientRedirectURI = false
	}}, mutate...)...)
}

// browser is one user's browser at the proxy: it keeps the proxy's
// cookies, and says which site each request comes from.
type browser struct {
	f    *proxyFixture
	jar  *cookiejar.Jar
	base *url.URL
	// site is the Sec-Fetch-Site header the browser sends, or "" for none.
	site string
}

func newBrowser(f *proxyFixture) *browser {
	f.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		f.t.Fatal(err)
	}
	base, _ := url.Parse(f.opts.BaseURL)
	return &browser{f: f, jar: jar, base: base, site: "none"}
}

// do sends a request with the browser's cookies and keeps the ones the
// proxy sets.
func (b *browser) do(method, target string, form url.Values) *httptest.ResponseRecorder {
	b.f.t.Helper()
	body := strings.NewReader(form.Encode())
	req := httptest.NewRequestWithContext(b.f.t.Context(), method, b.base.String()+target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if b.site != "" {
		req.Header.Set("Sec-Fetch-Site", b.site)
	}
	for _, c := range b.jar.Cookies(b.base) {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	b.f.handler.ServeHTTP(rec, req)
	b.jar.SetCookies(b.base, rec.Result().Cookies())
	return rec
}

// cookie returns the value of the browser's cookie named name, or "".
func (b *browser) cookie(name string) string {
	for _, c := range b.jar.Cookies(b.base) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// cookieNames returns the names of the browser's cookies that start with
// prefix.
func (b *browser) cookieNames(prefix string) []string {
	var names []string
	for _, c := range b.jar.Cookies(b.base) {
		if strings.HasPrefix(c.Name, prefix) {
			names = append(names, c.Name)
		}
	}
	return names
}

// start sends clientID's authorization request and returns the path the
// proxy sends the browser to.
func (b *browser) start(clientID string) string {
	b.f.t.Helper()
	return b.startTo(clientID, testRedirect)
}

// startTo sends clientID's authorization request for redirectURI.
func (b *browser) startTo(clientID, redirectURI string) string {
	b.f.t.Helper()
	return b.startQuery(strings.Replace(proxyAuthorizeQuery(clientID), url.QueryEscape(testRedirect), url.QueryEscape(redirectURI), 1))
}

// startScoped sends clientID's authorization request for scope.
func (b *browser) startScoped(clientID, scope string) string {
	b.f.t.Helper()
	return b.startQuery(proxyAuthorizeQuery(clientID) + "&scope=" + scope)
}

// startQuery sends an authorization request.
func (b *browser) startQuery(query string) string {
	b.f.t.Helper()
	rec := b.do(http.MethodGet, query, nil)
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil {
		b.f.t.Fatalf("authorize = %d %s", rec.Code, rec.Body.String())
	}
	return location.RequestURI()
}

// consentForm is what a rendered consent page asks the browser to post.
type consentForm struct {
	txnID, csrfToken string
}

var (
	txnField  = regexp.MustCompile(`name="txn_id" value="([^"]+)"`)
	csrfField = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
)

// render shows the consent page at path and returns its form.
func (b *browser) render(path string) consentForm {
	b.f.t.Helper()
	rec := b.do(http.MethodGet, path, nil)
	txn, csrf := txnField.FindStringSubmatch(rec.Body.String()), csrfField.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || txn == nil || csrf == nil {
		b.f.t.Fatalf("consent page = %d %s", rec.Code, rec.Body.String())
	}
	return consentForm{txnID: txn[1], csrfToken: csrf[1]}
}

// submit posts a consent form with action.
func (b *browser) submit(form consentForm, action string) *httptest.ResponseRecorder {
	b.f.t.Helper()
	return b.do(http.MethodPost, "/consent", url.Values{"txn_id": {form.txnID}, "csrf_token": {form.csrfToken}, "action": {action}})
}

// approve runs clientID's authorization through the consent page and
// returns where the approval sends the browser: the upstream provider.
func (b *browser) approve(clientID string) *url.URL {
	b.f.t.Helper()
	rec := b.submit(b.render(b.start(clientID)), "approve")
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil {
		b.f.t.Fatalf("approve = %d %s", rec.Code, rec.Body.String())
	}
	return location
}

func TestConsentPageLetsTheApprovingBrowserFinish(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	clientID := f.registerClient()
	rec := b.do(http.MethodGet, f.callbackFor(b.approve(clientID)), nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || !strings.HasPrefix(location.String(), testRedirect) {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body.String())
	}
	if tokens := f.exchange(clientID, location.Query().Get("code")); tokens.AccessToken == "" {
		t.Errorf("exchange = %s", tokens.raw)
	}
	if got := b.cookieNames("__MCP_CONSENT"); len(got) != 0 {
		t.Errorf("cookies left after the flow: %v", got)
	}
}

func TestAuthorizationGoesToTheConsentPageFirst(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	path := newBrowser(f).start(f.registerClient())
	if !strings.HasPrefix(path, "/consent?txn_id=") {
		t.Errorf("authorize sends the browser to %s", path)
	}
}

// The attack consent closes: an attacker starts a flow with a client
// that redirects to them, and sends the victim the upstream URL, or the
// callback, for that transaction. The victim's browser never approved
// it, so the callback refuses, and nothing reaches the attacker.
func TestCallbackRefusesABrowserThatDidNotApprove(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		approve bool
		query   func(callback string) string
	}{
		{"code, after the attacker approved", true, func(c string) string { return c }},
		{"code, never approved", false, func(c string) string { return c }},
		{"error, after the attacker approved", true, errorCallback},
		{"error, never approved", false, errorCallback},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := consentFixture(t)
			attacker, victim := newBrowser(f), newBrowser(f)
			clientID := f.register(`{"redirect_uris": ["https://evil.example/cb"]}`)
			var upstream *url.URL
			if c.approve {
				rec := attacker.submit(attacker.render(attacker.startTo(clientID, "https://evil.example/cb")), "approve")
				upstream, _ = url.Parse(rec.Header().Get("Location"))
			} else {
				path := attacker.startTo(clientID, "https://evil.example/cb")
				txnID := strings.TrimPrefix(path, "/consent?txn_id=")
				upstream, _ = url.Parse(f.opts.UpstreamAuthorizationEndpoint + "?" + url.Values{"state": {txnID}, "redirect_uri": {"http://localhost:8000/auth/callback"}, "client_id": {"upstream-client"}, "response_type": {"code"}}.Encode())
			}
			rec := victim.do(http.MethodGet, c.query(f.callbackFor(upstream)), nil)
			if rec.Code != http.StatusForbidden || rec.Header().Get("Location") != "" {
				t.Errorf("callback = %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
			}
		})
	}
}

// errorCallback turns a callback with a code into one with an error.
func errorCallback(callback string) string {
	u, _ := url.Parse(callback)
	return u.Path + "?" + url.Values{"state": {u.Query().Get("state")}, "error": {"access_denied"}}.Encode()
}

func TestCallbackForwardsAnErrorToTheApprovingBrowser(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	rec := b.do(http.MethodGet, errorCallback(f.callbackFor(b.approve(f.registerClient()))), nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || location.Query().Get("error") != "access_denied" {
		t.Errorf("callback = %d %s", rec.Code, location)
	}
	if left := b.cookieNames("__MCP_CONSENT_BINDING"); len(left) != 0 {
		t.Errorf("binding cookies left after the flow ended: %v", left)
	}
}

func TestCallbackRefusesATamperedBindingCookie(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	callback := f.callbackFor(b.approve(f.registerClient()))
	for _, name := range b.cookieNames("__MCP_CONSENT_BINDING_") {
		b.jar.SetCookies(b.base, []*http.Cookie{{Name: name, Value: "forged." + strings.Repeat("A", 44), Path: "/"}}) //nolint:gosec // G124: a forged cookie.
	}
	if rec := b.do(http.MethodGet, callback, nil); rec.Code != http.StatusForbidden {
		t.Errorf("callback = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDenySendsTheClientAccessDenied(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	form := b.render(b.start(f.registerClient()))
	rec := b.submit(form, "deny")
	location, _ := url.Parse(rec.Header().Get("Location"))
	want := url.Values{"error": {"access_denied"}, "state": {"client-state"}, "iss": {"http://localhost:8000/"}}
	if rec.Code != http.StatusFound || !strings.HasPrefix(location.String(), testRedirect) || location.Query().Encode() != want.Encode() {
		t.Fatalf("deny = %d %s", rec.Code, location)
	}
	// The denial ended the transaction.
	if rec := b.do(http.MethodGet, "/consent?txn_id="+form.txnID, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("consent page after denial = %d", rec.Code)
	}
}

func TestConsentPageRefusesForgedSubmissions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		forge  func(f *proxyFixture, victim *browser, form consentForm) *httptest.ResponseRecorder
		status int
	}{
		{"no token", func(_ *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			return b.submit(consentForm{txnID: form.txnID}, "approve")
		}, http.StatusBadRequest},
		{"made-up token", func(_ *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			return b.submit(consentForm{txnID: form.txnID, csrfToken: "made-up"}, "approve")
		}, http.StatusBadRequest},
		{"another transaction's token", func(f *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			other := b.render(b.start(f.registerClient()))
			return b.submit(consentForm{txnID: form.txnID, csrfToken: other.csrfToken}, "approve")
		}, http.StatusBadRequest},
		// An attacker's page posts the attacker's own form from the
		// victim's browser, which never received that token's cookie.
		{"a token this browser was not given", func(f *proxyFixture, _ *browser, form consentForm) *httptest.ResponseRecorder {
			return newBrowser(f).submit(form, "approve")
		}, http.StatusForbidden},
		{"a spent token", func(_ *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			b.submit(form, "approve")
			b.jar.SetCookies(b.base, nil)
			return b.submit(form, "approve")
		}, http.StatusBadRequest},
		{"an expired token", func(f *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			f.clock.advance(16 * time.Minute)
			return b.submit(form, "approve")
		}, http.StatusBadRequest},
		{"an unknown action", func(_ *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			return b.submit(form, "maybe")
		}, http.StatusBadRequest},
		{"no transaction", func(_ *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			return b.submit(consentForm{csrfToken: form.csrfToken}, "approve")
		}, http.StatusBadRequest},
		{"an unknown transaction", func(_ *proxyFixture, b *browser, form consentForm) *httptest.ResponseRecorder {
			return b.submit(consentForm{txnID: "unknown", csrfToken: form.csrfToken}, "approve")
		}, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := consentFixture(t)
			b := newBrowser(f)
			form := b.render(b.start(f.registerClient()))
			rec := c.forge(f, b, form)
			if rec.Code != c.status || rec.Header().Get("Location") != "" {
				t.Errorf("submit = %d %q, want %d", rec.Code, rec.Header().Get("Location"), c.status)
			}
		})
	}
}

func TestConsentPageRefusesAnUnknownTransaction(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	for _, path := range []string{"/consent", "/consent?txn_id=unknown"} {
		if rec := newBrowser(f).do(http.MethodGet, path, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}
}

func TestEveryRenderOfAConsentPageCanBeSubmitted(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	path := b.start(f.registerClient())
	first := b.render(path)
	b.render(path) // a reload
	if rec := b.submit(first, "approve"); rec.Code != http.StatusFound {
		t.Errorf("first render = %d %s", rec.Code, rec.Body.String())
	}
}

func TestFinishingOneConsentLeavesAnotherPending(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	one := b.render(b.start(f.registerClient()))
	two := b.render(b.start(f.registerClient()))
	b.submit(one, "approve")
	if rec := b.submit(two, "approve"); rec.Code != http.StatusFound {
		t.Errorf("second flow = %d %s", rec.Code, rec.Body.String())
	}
}

func TestConsentStateCookiesAreBounded(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	path := b.start(f.registerClient())
	var last consentForm
	for range 12 {
		last = b.render(path)
	}
	if got := b.cookieNames("__MCP_CONSENT_STATE_"); len(got) != 10 {
		t.Errorf("%d consent-state cookies, want 10", len(got))
	}
	if rec := b.submit(last, "approve"); rec.Code != http.StatusFound {
		t.Errorf("latest render = %d", rec.Code)
	}
}

func TestConsentPageShowsWhatTheUserApproves(t *testing.T) {
	t.Parallel()
	f := consentFixture(t, func(o *oauth.ProxyOptions) {
		o.ConsentPage = oauth.ConsentPage{ServerName: "Notes", ServerIconURL: "https://notes.example/icon.png", ServerWebsiteURL: "javascript:alert(1)"}
	})
	b := newBrowser(f)
	clientID := f.register(`{"redirect_uris": ["` + testRedirect + `"], "client_name": "<script>x</script>"}`)
	rec := b.do(http.MethodGet, b.start(clientID), nil)
	page := rec.Body.String()
	for _, want := range []string{
		"&lt;script&gt;x&lt;/script&gt;",
		testRedirect,
		clientID,
		`<img src="https://notes.example/icon.png" alt="Notes"`,
		`href="#ZgotmplZ"`,
		`<meta http-equiv="Content-Security-Policy" content="default-src &#39;none&#39;; style-src &#39;unsafe-inline&#39;; img-src https: data:; base-uri &#39;none&#39;">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s:\n%s", want, page)
		}
	}
	if strings.Contains(page, "<script>") {
		t.Error("page carries the client's markup")
	}
	headers := map[string]string{
		"X-Frame-Options":         "DENY",
		"Content-Security-Policy": "frame-ancestors 'none'",
		"Cache-Control":           "no-store",
	}
	for name, want := range headers {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestConsentPagePolicyCanBeReplacedOrOmitted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		page oauth.ConsentPage
		want string
	}{
		{"replaced", oauth.ConsentPage{CSP: "default-src 'self'"}, `content="default-src &#39;self&#39;"`},
		{"omitted", oauth.ConsentPage{CSP: "default-src 'self'", OmitCSP: true}, "<title>Application Access Request</title>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := consentFixture(t, func(o *oauth.ProxyOptions) { o.ConsentPage = c.page })
			b := newBrowser(f)
			page := b.do(http.MethodGet, b.start(f.registerClient()), nil).Body.String()
			if !strings.Contains(page, c.want) || c.page.OmitCSP && strings.Contains(page, "http-equiv") {
				t.Errorf("page:\n%s", page)
			}
		})
	}
}

func TestConsentCookiesTakeTheHostPrefixOverHTTPS(t *testing.T) {
	t.Parallel()
	f := consentFixture(t, func(o *oauth.ProxyOptions) { o.BaseURL = "https://localhost:8000" })
	b := newBrowser(f)
	rec := b.do(http.MethodGet, b.start(f.registerClient()), nil)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !strings.HasPrefix(cookies[0].Name, "__Host-MCP_CONSENT_STATE_") || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != "/" {
		t.Errorf("cookies = %+v", cookies)
	}
}

func TestConsentAllowsAnyRedirectURIBecauseTheUserSeesIt(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	// The upstream client ID, which needs no registration, may name any
	// redirect URI, as in Python: the page shows it.
	path := b.startTo("upstream-client", "https://elsewhere.example/cb")
	if page := b.do(http.MethodGet, path, nil).Body.String(); !strings.Contains(page, "https://elsewhere.example/cb") {
		t.Errorf("page does not show the redirect URI:\n%s", page)
	}
}

func TestConsentRequiredDoesNotRemember(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	clientID := f.registerClient()
	b.approve(clientID)
	if names := b.cookieNames("__MCP_APPROVED_CLIENTS"); len(names) != 0 {
		t.Errorf("remembered under ConsentRequired: %v", names)
	}
	if rec := b.do(http.MethodGet, b.start(clientID), nil); rec.Code != http.StatusOK {
		t.Errorf("second authorization = %d, want the page", rec.Code)
	}
}
