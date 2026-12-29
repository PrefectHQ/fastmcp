package oauth

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The consent page's limits, Python FastMCP's.
const (
	// consentStateExpiry is how long a rendered consent page can be
	// submitted, and how long an approval binds the browser to the
	// callback: a transaction's lifetime.
	consentStateExpiry = transactionExpiry
	// maxConsentStates bounds the consent-state cookies a browser
	// carries, one per render, so many pending flows cannot grow the
	// Cookie header without limit.
	maxConsentStates = 10
	// maxRememberedClients bounds the remembered approvals and denials,
	// which keeps the Cookie header under reverse proxies' limits.
	maxRememberedClients = 25
	// rememberedExpiry is how long a remembered decision lasts.
	rememberedExpiry = 365 * 24 * time.Hour
)

// The consent cookies' base names, Python FastMCP's. Over HTTPS each
// takes the __Host- prefix, which a browser accepts only from this host
// with Secure and Path=/, so a sibling subdomain cannot plant one.
const (
	cookieConsentBinding = "MCP_CONSENT_BINDING"
	cookieConsentState   = "MCP_CONSENT_STATE"
	cookieApproved       = "MCP_APPROVED_CLIENTS"
	cookieDenied         = "MCP_DENIED_CLIENTS"
)

// consentPath is the path of the consent page, under BaseURL.
const consentPath = "/consent"

// defaultConsentCSP is the consent page's Content-Security-Policy,
// Python FastMCP's. It leaves out form-action: Chrome applies form-action
// to every redirect after the submission, so it would block a client
// whose https callback redirects on to a custom scheme, and the form only
// posts to the page itself.
const defaultConsentCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src https: data:; base-uri 'none'"

// ConsentPage configures the page on which a [Proxy] asks the user to
// approve a client. Python FastMCP takes the server's name, icon, and
// website from the FastMCP server; a Proxy does not see the server, so
// they are set here.
type ConsentPage struct {
	// ServerName names the MCP server on the page. The default is
	// "FastMCP".
	ServerName string
	// ServerIconURL is the logo the page shows. With none, the page
	// shows no logo; Python shows FastMCP's, from its website.
	ServerIconURL string
	// ServerWebsiteURL, when set, links the server's name.
	ServerWebsiteURL string
	// CSP replaces the page's Content-Security-Policy, Python's
	// consent_csp_policy.
	CSP string
	// OmitCSP sends the page without a Content-Security-Policy meta tag,
	// Python's consent_csp_policy="". The page still refuses to be framed.
	OmitCSP bool
}

// consentCSRFToken is one CSRF token issued for one render of the consent
// page, kept under the token's SHA-256 hash. Each render has its own key,
// so two renders in flight at once, such as a reload, cannot overwrite
// each other's token, across replicas too. Python FastMCP's
// ConsentCSRFToken.
type consentCSRFToken struct {
	TxnID     string  `json:"txn_id"`
	ExpiresAt float64 `json:"expires_at"`
}

// showsConsent reports whether the proxy asks the user before it sends
// them to the upstream provider.
func (m ConsentMode) showsConsent() bool {
	return m == ConsentRequired || m == ConsentRemember
}

// consentURL is where an authorization goes first when the proxy shows
// the consent page.
func (p *Proxy) consentURL(txnID string) string {
	return p.base + consentPath + "?" + url.Values{"txn_id": {txnID}}.Encode()
}

// consent serves the consent page: GET shows it, or in ConsentRemember
// mode answers from a remembered decision, and POST takes the user's
// decision.
func (p *Proxy) consent(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		p.submitConsent(w, r)
		return
	}
	p.showConsent(w, r)
}

// expiredConsent is the consent page's message for a transaction it does
// not know.
const expiredConsent = "Invalid or expired transaction"

// showConsent shows the consent page for the transaction in the query,
// with a new CSRF token. In ConsentRemember mode a decision this browser
// made before, for the same client, redirect URI, and scopes, answers at
// once, unless the request came from another site.
func (p *Proxy) showConsent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	txn, ok := p.consentTransaction(w, r, r.URL.Query().Get("txn_id"))
	if !ok {
		return
	}
	if p.opts.Consent == ConsentRemember && p.answerRemembered(w, r, txn) {
		return
	}
	csrfToken := tokenURLSafe(32)
	issuedAt := p.opts.Now()
	record := consentCSRFToken{TxnID: txn.TxnID, ExpiresAt: pyTime(issuedAt.Add(consentStateExpiry))}
	if err := p.consentCSRF.Put(ctx, hashToken(csrfToken), record, consentStateExpiry); err != nil {
		p.consentFailed(w, err)
		return
	}
	client, err := p.client(ctx, txn.ClientID)
	if err != nil {
		p.consentFailed(w, err)
		return
	}
	page := p.renderConsentPage(txn, client, csrfToken)
	stateName := p.cookieName(consentStateName(csrfToken))
	p.setCookie(w, stateName, p.signCookie(consentStateValue(txn.TxnID, issuedAt)), consentStateExpiry)
	// The cookie just set always stays; the oldest of the others go to
	// make room, by the time each carries, so no state shared between
	// renders is needed.
	others := p.consentStates(r)
	delete(others, stateName)
	if surplus := len(others) + 1 - maxConsentStates; surplus > 0 {
		names := slices.SortedFunc(maps.Keys(others), func(a, b string) int {
			return cmp.Compare(others[a].issuedAt, others[b].issuedAt)
		})
		for _, name := range names[:surplus] {
			p.expireCookie(w, name)
		}
	}
	securePage(w, http.StatusOK, page)
}

// answerRemembered answers from a remembered decision and reports
// whether it did. Only a navigation from the proxy's own site, or one the
// user started, such as a typed URL, counts: a request from another site
// is how an attacker would reuse a user's approval, so it gets the page.
// A browser that sends no Sec-Fetch-Site gets the page too.
func (p *Proxy) answerRemembered(w http.ResponseWriter, r *http.Request, txn ProxyTransaction) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "same-site", "none":
	default:
		p.logger.Info("Silent consent skipped: the request came from another site, or did not say", "txn_id", txn.TxnID)
		return false
	}
	key := consentKey(txn.ClientID, txn.ClientRedirectURI, txn.Scopes)
	switch {
	case slices.Contains(p.readListCookie(r, cookieApproved), key):
		p.approve(w, r.Context(), txn)
		return true
	case slices.Contains(p.readListCookie(r, cookieDenied), key):
		p.deny(w, r.Context(), txn)
		return true
	}
	return false
}

// submitConsent takes the user's decision from the consent form. The
// form's CSRF token must be one a render of this transaction issued, and
// this browser must carry the cookie that render set with it, so another
// site cannot submit the form for the user with a token it got itself.
func (p *Proxy) submitConsent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f, err := readForm(r)
	if err != nil {
		bodyFailed(w, err)
		return
	}
	txn, ok := p.consentTransaction(w, r, f["txn_id"])
	if !ok {
		return
	}
	csrfToken := f["csrf_token"]
	if !p.validCSRFToken(ctx, w, txn.TxnID, csrfToken) {
		return
	}
	stateName := p.cookieName(consentStateName(csrfToken))
	if state, ok := p.consentStates(r)[stateName]; !ok || !hmac.Equal([]byte(state.txnID), []byte(txn.TxnID)) {
		p.logger.Warn("CSRF double-submit check failed (possible cross-site consent forgery)", "txn_id", txn.TxnID)
		consentError(w, http.StatusForbidden, "Authorization session mismatch. Please try authenticating again.")
		return
	}
	action := f["action"]
	if action != "approve" && action != "deny" {
		consentError(w, http.StatusBadRequest, "Invalid action")
		return
	}
	// Deleting the token is what spends it, so of several submissions of
	// one form only one acts.
	spent, err := p.consentCSRF.Delete(ctx, hashToken(csrfToken))
	if err != nil {
		p.consentFailed(w, err)
		return
	}
	if !spent {
		consentError(w, http.StatusBadRequest, "Invalid or expired consent token")
		return
	}
	for name, state := range p.consentStates(r) {
		if hmac.Equal([]byte(state.txnID), []byte(txn.TxnID)) {
			p.expireCookie(w, name)
		}
	}
	key := consentKey(txn.ClientID, txn.ClientRedirectURI, txn.Scopes)
	if action == "approve" {
		p.remember(w, r, cookieApproved, key)
		p.approve(w, ctx, txn)
		return
	}
	p.remember(w, r, cookieDenied, key)
	p.deny(w, ctx, txn)
}

// consentTransaction returns the transaction txnID names, and otherwise
// answers the request itself.
func (p *Proxy) consentTransaction(w http.ResponseWriter, r *http.Request, txnID string) (ProxyTransaction, bool) {
	if txnID == "" {
		consentError(w, http.StatusBadRequest, expiredConsent)
		return ProxyTransaction{}, false
	}
	txn, found, err := p.transactions.Get(r.Context(), txnID)
	if err != nil {
		p.consentFailed(w, err)
		return ProxyTransaction{}, false
	}
	if !found {
		consentError(w, http.StatusBadRequest, expiredConsent)
		return ProxyTransaction{}, false
	}
	return txn, true
}

// validCSRFToken reports whether token was issued by a render of txnID's
// consent page and has not expired, and otherwise answers the request.
func (p *Proxy) validCSRFToken(ctx context.Context, w http.ResponseWriter, txnID, token string) bool {
	var record consentCSRFToken
	found := false
	if token != "" {
		var err error
		if record, found, err = p.consentCSRF.Get(ctx, hashToken(token)); err != nil {
			p.consentFailed(w, err)
			return false
		}
	}
	if !found || !hmac.Equal([]byte(record.TxnID), []byte(txnID)) || pyTime(p.opts.Now()) > record.ExpiresAt {
		consentError(w, http.StatusBadRequest, "Invalid or expired consent token")
		return false
	}
	return true
}

// approve records the approval on the transaction as a consent token, and
// sends the user on to the upstream provider with a cookie that carries
// the token. The callback requires that cookie, so only the browser that
// approved can finish the flow: a user lured straight to the upstream
// provider with an attacker's transaction has no such cookie.
func (p *Proxy) approve(w http.ResponseWriter, ctx context.Context, txn ProxyTransaction) { //nolint:revive // w first, as in every handler here.
	token := tokenURLSafe(32)
	txn.ConsentToken = &token
	if err := p.transactions.Put(ctx, txn.TxnID, txn, transactionExpiry); err != nil {
		p.consentFailed(w, err)
		return
	}
	p.setCookie(w, p.bindingCookieName(txn.TxnID), p.signCookie(token), consentStateExpiry)
	redirect(w, p.upstreamAuthorizeURL(txn))
}

// deny sends the user back to the client with access_denied, when the
// client may still use its redirect URI. Like an upstream error, a
// denial ends the transaction; Python keeps it.
func (p *Proxy) deny(w http.ResponseWriter, ctx context.Context, txn ProxyTransaction) { //nolint:revive // w first, as in every handler here.
	p.forwardUpstreamError(ctx, w, txn, "access_denied", "")
}

// remember adds key to the remembered decisions in the list cookie
// named base, as the most recent, in ConsentRemember mode. ConsentRequired
// never reads them, so it sets none.
func (p *Proxy) remember(w http.ResponseWriter, r *http.Request, base, key string) {
	if p.opts.Consent != ConsentRemember {
		return
	}
	keys := slices.DeleteFunc(p.readListCookie(r, base), func(k string) bool { return k == key })
	keys = append(keys, key)
	keys = keys[max(0, len(keys)-maxRememberedClients):]
	payload, _ := json.Marshal(keys)
	p.setCookie(w, p.cookieName(base), p.signCookie(base64.StdEncoding.EncodeToString(payload)), rememberedExpiry)
}

// checkConsentBinding reports whether the callback for txn comes from the
// browser that approved it, and otherwise answers the callback itself.
func (p *Proxy) checkConsentBinding(w http.ResponseWriter, r *http.Request, txn ProxyTransaction) bool {
	if txn.ConsentToken == nil || *txn.ConsentToken == "" {
		p.logger.Error("Transaction missing consent_token", "txn_id", txn.TxnID)
		consentError(w, http.StatusForbidden, "Invalid authorization flow. Please try authenticating again.")
		return false
	}
	cookie, err := r.Cookie(p.bindingCookieName(txn.TxnID))
	if err == nil {
		if token, ok := p.verifyCookie(cookie.Value); ok && hmac.Equal([]byte(token), []byte(*txn.ConsentToken)) {
			return true
		}
	}
	p.logger.Warn("Consent binding cookie missing or invalid (possible confused deputy attack)", "txn_id", txn.TxnID)
	consentError(w, http.StatusForbidden, "Authorization session mismatch. This can happen if you followed a link from another person or your session expired. Please try authenticating again.")
	return false
}

// consentFailed answers a store failure on the consent page.
func (p *Proxy) consentFailed(w http.ResponseWriter, err error) {
	p.logger.Error("Error in consent handler", "error", err)
	consentError(w, http.StatusInternalServerError, "Internal server error. Please try again.")
}

// consentKey is the key of a remembered decision: the client, the
// redirect URI, and the scopes the page showed, so a decision applies
// only to a later request for the same three. The parts are hashed, so
// the key is unambiguous and its length does not grow with the scopes.
// It is Python FastMCP's _make_client_key, except that the redirect URI
// is taken exactly as the page showed it, where Python normalizes it and
// so lets one approval cover variants such as a different ;params or
// fragment. A key matches Python's for a redirect URI that is already in
// Python's normal form.
func consentKey(clientID, redirectURI string, scopes []string) string {
	unique := slices.Compact(slices.Sorted(slices.Values(scopes)))
	parts := make([]string, len(unique))
	for i, s := range unique {
		parts[i] = pyJSONString(s)
	}
	material := "[" + pyJSONString(clientID) + "," + pyJSONString(redirectURI) + ",[" + strings.Join(parts, ",") + "]]"
	sum := sha256.Sum256([]byte(material))
	return hex.EncodeToString(sum[:])
}

// pyJSONString writes s as Python's json.dumps does, with every
// character outside ASCII escaped.
func pyJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || r > 0x7e && r <= 0xffff:
			b.WriteString(`\u` + hex4(r))
		case r > 0xffff:
			r -= 0x10000
			b.WriteString(`\u` + hex4(0xd800+(r>>10)) + `\u` + hex4(0xdc00+(r&0x3ff)))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// hex4 writes r as four lowercase hex digits.
func hex4(r rune) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[r>>12&0xf], digits[r>>8&0xf], digits[r>>4&0xf], digits[r&0xf]})
}

// hashToken is the key a token's record is kept under, its SHA-256 in
// hex, so the store never holds the token. Python FastMCP's _hash_token.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// consentStateName is the base name of the cookie that carries one CSRF
// token's consent state. It is named for the token's hash, not the
// token, since cookie names are logged more often than values, and each
// render's cookie has its own name, so two renders at once cannot
// overwrite each other's.
func consentStateName(csrfToken string) string {
	return cookieConsentState + "_" + hashToken(csrfToken)[:32]
}

// consentStateValue is a consent-state cookie's payload: the transaction
// and when the token was issued, base64 JSON.
func consentStateValue(txnID string, issuedAt time.Time) string {
	payload, _ := json.Marshal(map[string]any{"txn": txnID, "iat": pyTime(issuedAt)})
	return base64.StdEncoding.EncodeToString(payload)
}

// consentState is what a consent-state cookie says.
type consentState struct {
	txnID    string
	issuedAt float64
}

// consentStates returns the consent-state cookies the browser sent whose
// signatures verify, by name.
func (p *Proxy) consentStates(r *http.Request) map[string]consentState {
	prefix := p.cookieName(cookieConsentState + "_")
	states := map[string]consentState{}
	for _, cookie := range r.Cookies() {
		if !strings.HasPrefix(cookie.Name, prefix) {
			continue
		}
		payload, ok := p.verifyCookie(cookie.Value)
		if !ok {
			continue
		}
		var data struct {
			Txn *string  `json:"txn"`
			Iat *float64 `json:"iat"`
		}
		decoded, err := base64.StdEncoding.DecodeString(payload)
		if err != nil || json.Unmarshal(decoded, &data) != nil || data.Txn == nil || data.Iat == nil {
			continue
		}
		states[cookie.Name] = consentState{txnID: *data.Txn, issuedAt: *data.Iat}
	}
	return states
}

// readListCookie returns the signed list of strings in the cookie named
// base, or nil when it is missing or does not verify.
func (p *Proxy) readListCookie(r *http.Request, base string) []string {
	cookie, err := r.Cookie(p.cookieName(base))
	if err != nil {
		return nil
	}
	payload, ok := p.verifyCookie(cookie.Value)
	if !ok {
		return nil
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	var values []string
	if err != nil || json.Unmarshal(decoded, &values) != nil {
		return nil
	}
	return values
}

// bindingCookieName is the name of the cookie that binds txnID's approval
// to the browser, its own per transaction, so two approvals at once
// cannot overwrite each other's.
func (p *Proxy) bindingCookieName(txnID string) string {
	return p.cookieName(cookieConsentBinding + "_" + hashToken(txnID)[:32])
}

// cookieName is a consent cookie's name: __Host- over HTTPS, and __ over
// plain HTTP, where a browser refuses __Host-.
func (p *Proxy) cookieName(base string) string {
	if p.https() {
		return "__Host-" + base
	}
	return "__" + base
}

// https reports whether the proxy is served over HTTPS, so its cookies
// are Secure.
func (p *Proxy) https() bool {
	return strings.HasPrefix(strings.ToLower(p.opts.BaseURL), "https://")
}

// setCookie sets a consent cookie: HttpOnly, SameSite=Lax so the browser
// sends it on the upstream provider's redirect back, Path=/ as __Host-
// requires, and Secure over HTTPS.
func (p *Proxy) setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	// Secure is set over HTTPS; a browser refuses a Secure cookie from the
	// plain HTTP that development uses.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set over HTTPS.
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		Secure:   p.https(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// expireCookie removes a consent cookie, with the attributes it was set
// with.
func (p *Proxy) expireCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is set over HTTPS.
		Name:     name,
		Path:     "/",
		MaxAge:   -1,
		Secure:   p.https(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// cookieKey is the key the consent cookies are signed with, Python
// FastMCP's: the upstream client secret, or the JWT signing key without
// one.
func (p *Proxy) cookieKey() []byte {
	if p.opts.UpstreamClientSecret != "" {
		return []byte(p.opts.UpstreamClientSecret)
	}
	return p.signingKey
}

// signCookie returns payload signed with HMAC-SHA256, as
// payload.base64(signature), Python FastMCP's _sign_cookie.
func (p *Proxy) signCookie(payload string) string {
	mac := hmac.New(sha256.New, p.cookieKey())
	mac.Write([]byte(payload))
	return payload + "." + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// verifyCookie returns the payload of a signed cookie value, and false
// when its signature does not verify.
func (p *Proxy) verifyCookie(value string) (string, bool) {
	i := strings.LastIndexByte(value, '.')
	if i < 0 {
		return "", false
	}
	payload, signature := value[:i], value[i+1:]
	got, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, p.cookieKey())
	mac.Write([]byte(payload))
	if !hmac.Equal(got, mac.Sum(nil)) {
		return "", false
	}
	return payload, true
}
