package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/oauth2"
)

// Limits on what an authorization request stores. A client's state is an
// opaque value it gets back, for which 4 KiB is plenty; an S256 challenge
// is 43 bytes, and RFC 7636 caps a verifier at 128.
const (
	maxStateLength         = 4096
	maxCodeChallengeLength = 128
)

// Authorize starts a transaction for a checked authorization request and
// returns where to send the user: the upstream provider's authorization
// endpoint, with the proxy's callback, its own PKCE challenge, and the
// transaction ID as the state.
func (b *proxyBackend) Authorize(ctx context.Context, client *Client, params AuthorizationParams) (string, error) {
	// The request is unauthenticated and its transaction is kept for 15
	// minutes, so what it stores is capped. The redirect URI is capped
	// before this, and the scopes are a subset of the client's.
	switch {
	case len(params.State) > maxStateLength:
		return "", &AuthorizeError{Code: "invalid_request", Description: fmt.Sprintf("state must be at most %d bytes", maxStateLength)}
	case len(params.CodeChallenge) > maxCodeChallengeLength:
		return "", &AuthorizeError{Code: "invalid_request", Description: fmt.Sprintf("code_challenge must be at most %d bytes", maxCodeChallengeLength)}
	}
	if hook := b.p.opts.Hooks.Authorize; hook != nil {
		return hook(ctx, client, params, b.p.authorize)
	}
	return b.p.authorize(ctx, client, params)
}

// authorize is the default of [ProxyHooks.Authorize]. When the proxy
// shows the consent page, it sends the user there first.
func (p *Proxy) authorize(ctx context.Context, client *Client, params AuthorizationParams) (string, error) {
	txn := ProxyTransaction{
		TxnID:               tokenURLSafe(32),
		ClientID:            client.ClientID,
		ClientRedirectURI:   params.RedirectURI,
		ClientState:         params.State,
		CodeChallenge:       &params.CodeChallenge,
		CodeChallengeMethod: "S256",
		// A request without a scope is authorized for the proxy's
		// required scopes, decided once here for every later step.
		Scopes:    params.Scopes,
		CreatedAt: pyTime(p.opts.Now()),
	}
	if len(txn.Scopes) == 0 {
		txn.Scopes = p.RequiredScopes()
	}
	if txn.Scopes == nil {
		txn.Scopes = []string{}
	}
	if params.Resource != "" {
		txn.Resource = &params.Resource
	}
	if !p.opts.SkipPKCEForwarding {
		verifier := tokenURLSafe(36)
		txn.ProxyCodeVerifier = &verifier
	}
	if err := p.transactions.Put(ctx, txn.TxnID, txn, transactionExpiry); err != nil {
		return "", err
	}
	if p.opts.Consent.showsConsent() {
		return p.consentURL(txn.TxnID), nil
	}
	return p.upstreamAuthorizeURL(txn), nil
}

// upstreamAuthorizeURL returns the upstream authorization URL for txn,
// through the hook when there is one.
func (p *Proxy) upstreamAuthorizeURL(txn ProxyTransaction) string {
	if hook := p.opts.Hooks.BuildUpstreamAuthorizeURL; hook != nil {
		return hook(txn, p.buildUpstreamAuthorizeURL)
	}
	return p.buildUpstreamAuthorizeURL(txn)
}

// buildUpstreamAuthorizeURL is the default of
// [ProxyHooks.BuildUpstreamAuthorizeURL], Python FastMCP's
// _build_upstream_authorize_url: the parameters in Python's order, with
// the extra parameters last, replacing any of the same name in place.
func (p *Proxy) buildUpstreamAuthorizeURL(txn ProxyTransaction) string {
	params := []queryParam{
		{"response_type", "code"},
		{"client_id", p.opts.UpstreamClientID},
		{"redirect_uri", p.callbackURL()},
		{"state", txn.TxnID},
	}
	scopes := txn.Scopes
	if len(scopes) == 0 {
		scopes = p.RequiredScopes()
	}
	if len(scopes) > 0 {
		params = append(params, queryParam{"scope", scopeString(scopes)})
	}
	if txn.ProxyCodeVerifier != nil && *txn.ProxyCodeVerifier != "" {
		params = append(params, queryParam{"code_challenge", s256(*txn.ProxyCodeVerifier)}, queryParam{"code_challenge_method", "S256"})
	}
	if !p.opts.SkipResourceForwarding && txn.Resource != nil && *txn.Resource != "" {
		params = append(params, queryParam{"resource", *txn.Resource})
	}
	params = setParams(params, p.opts.ExtraAuthorizeParams)
	separator := "?"
	if strings.Contains(p.opts.UpstreamAuthorizationEndpoint, "?") {
		separator = "&"
	}
	return p.opts.UpstreamAuthorizationEndpoint + separator + urlencode(params)
}

// setParams sets each of extra in params as Python's dict.update does: a
// name already there keeps its place. Extra names are added in sorted
// order, since a Go map has none.
func setParams(params []queryParam, extra map[string]string) []queryParam {
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		found := false
		for i := range params {
			if params[i].name == name {
				params[i].value, found = extra[name], true
			}
		}
		if !found {
			params = append(params, queryParam{name, extra[name]})
		}
	}
	return params
}

// callbackURL is the proxy's redirect URI at the upstream provider.
func (p *Proxy) callbackURL() string { return p.base + p.redirectPath }

// s256 returns the PKCE S256 challenge of verifier.
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// callback serves the redirect from the upstream provider, Python
// FastMCP's _handle_idp_callback: it exchanges the provider's code for
// its tokens, keeps them under a code of the proxy's bound to the
// client's PKCE challenge, and sends the user back to the client with
// that code and the client's state.
func (p *Proxy) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	idpCode, txnID, idpError := query.Get("code"), query.Get("state"), query.Get("error")
	if idpCode == "" && idpError == "" {
		errorPage(w, http.StatusBadRequest, "Missing authorization code or transaction ID from the identity provider.")
		return
	}
	var txn ProxyTransaction
	found := false
	if txnID != "" {
		var err error
		if txn, found, err = p.transactions.Get(ctx, txnID); err != nil {
			p.callbackFailed(w, err)
			return
		}
	}
	// With a consent page, only the browser that approved may finish the
	// flow, with a code or with an error, so a link to the callback
	// cannot redirect someone else's browser to the client.
	if found && p.opts.Consent.showsConsent() && !p.checkConsentBinding(w, r, txn) {
		return
	}
	switch {
	case idpError != "" && found:
		if p.opts.Consent.showsConsent() {
			p.expireCookie(w, p.bindingCookieName(txnID))
		}
		p.forwardUpstreamError(ctx, w, txn, idpError, query.Get("error_description"))
		return
	case idpError != "":
		description := query.Get("error_description")
		if description == "" {
			description = "Unknown error"
		}
		errorPage(w, http.StatusBadRequest, "Authentication failed: "+description)
		return
	case !found:
		errorPage(w, http.StatusBadRequest, expiredTransaction)
		return
	case !p.clientMayRedirect(ctx, w, txn):
		return
	}
	idpTokens, err := p.exchangeUpstreamCode(ctx, txn, idpCode)
	if err != nil {
		p.logger.Error("IdP token exchange failed", "error", err)
		errorPage(w, http.StatusInternalServerError, "Token exchange with identity provider failed.")
		return
	}
	// Deleting the transaction is what consumes it, so of two callbacks
	// for one transaction at once only one issues a code.
	consumed, err := p.transactions.Delete(ctx, txnID)
	if err != nil {
		p.callbackFailed(w, err)
		return
	}
	if !consumed {
		errorPage(w, http.StatusBadRequest, expiredTransaction)
		return
	}
	code := tokenURLSafe(32)
	now := p.opts.Now()
	record := clientCode{
		Resource:            p.jwt().audience,
		Issuer:              p.Issuer(),
		Code:                code,
		ClientID:            txn.ClientID,
		RedirectURI:         txn.ClientRedirectURI,
		CodeChallenge:       txn.CodeChallenge,
		CodeChallengeMethod: txn.CodeChallengeMethod,
		Scopes:              txn.Scopes,
		IDPTokens:           idpTokens,
		ExpiresAt:           float64(now.Add(proxyCodeExpiry).Unix()),
		CreatedAt:           pyTime(now),
	}
	if err := p.codes.Put(ctx, code, record, proxyCodeExpiry); err != nil {
		p.callbackFailed(w, err)
		return
	}
	if p.opts.Consent.showsConsent() {
		p.expireCookie(w, p.bindingCookieName(txnID))
	}
	redirect(w, BuildClientRedirect(txn.ClientRedirectURI, [][2]string{{"code", code}, {"state", txn.ClientState}}, p.Issuer()))
}

// expiredTransaction is the callback's message for a state that names no
// transaction.
const expiredTransaction = "Invalid or expired authorization transaction. Please try authenticating again."

// clientMayRedirect reports whether the transaction's client may still
// use its redirect URI, as the client's redirect rule decides now, and
// otherwise answers the callback itself. Python checks only the proxy's
// patterns here.
func (p *Proxy) clientMayRedirect(ctx context.Context, w http.ResponseWriter, txn ProxyTransaction) bool {
	client, err := p.client(ctx, txn.ClientID)
	if err != nil {
		p.callbackFailed(w, err)
		return false
	}
	if client == nil {
		errorPage(w, http.StatusBadRequest, "Invalid redirect URI")
		return false
	}
	if _, err := client.ValidateRedirectURI(&txn.ClientRedirectURI); err != nil {
		errorPage(w, http.StatusBadRequest, "Invalid redirect URI")
		return false
	}
	return true
}

// forwardUpstreamError sends an error from the upstream provider on to
// the client's redirect URI, as RFC 6749 section 4.1.2.1 says, when the
// client may still use it. The error ends the transaction, so its state
// cannot send a browser there again; Python keeps it.
func (p *Proxy) forwardUpstreamError(ctx context.Context, w http.ResponseWriter, txn ProxyTransaction, code, description string) {
	consumed, err := p.transactions.Delete(ctx, txn.TxnID)
	if err != nil {
		p.callbackFailed(w, err)
		return
	}
	if !consumed {
		errorPage(w, http.StatusBadRequest, expiredTransaction)
		return
	}
	if !p.clientMayRedirect(ctx, w, txn) {
		return
	}
	params := [][2]string{{"error", code}, {"state", txn.ClientState}}
	if description != "" {
		params = append(params, [2]string{"error_description", description})
	}
	redirect(w, BuildClientRedirect(txn.ClientRedirectURI, params, p.Issuer()))
}

// exchangeUpstreamCode redeems the upstream provider's code at its token
// endpoint, with the proxy's PKCE verifier.
func (p *Proxy) exchangeUpstreamCode(ctx context.Context, txn ProxyTransaction, code string) (map[string]any, error) {
	params := url.Values{"code": {code}, "redirect_uri": {p.callbackURL()}}
	if txn.ProxyCodeVerifier != nil {
		params.Set("code_verifier", *txn.ProxyCodeVerifier)
	}
	var scopes []string
	if hook := p.opts.Hooks.PrepareScopesForTokenExchange; hook != nil {
		scopes = hook(txn.Scopes)
	}
	if len(scopes) > 0 {
		params.Set("scope", scopeString(scopes))
	}
	for name, value := range p.opts.ExtraTokenParams {
		params.Set(name, value)
	}
	return p.upstream.fetchToken(ctx, p.opts.UpstreamTokenEndpoint, params)
}

// callbackFailed answers a store failure in the callback.
func (p *Proxy) callbackFailed(w http.ResponseWriter, err error) {
	p.logger.Error("Error in IdP callback handler", "error", err)
	errorPage(w, http.StatusInternalServerError, "Internal server error during OAuth callback processing. Please try again.")
}

// upstreamErrorCode returns the OAuth error code of an error response
// from the upstream provider, or "".
func upstreamErrorCode(err error) string {
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) {
		return retrieveErr.ErrorCode
	}
	return ""
}

// errorPage answers with an HTML page that shows an error to the person
// in the browser. html/template escapes the message, which may hold text
// from the request.
func errorPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	_ = errorPageTemplate.Execute(w, map[string]string{"Title": "OAuth Error", "Message": message})
}

var errorPageTemplate = template.Must(template.New("error").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>{{.Title}}</title>
</head>
<body>
<h1>{{.Title}}</h1>
<p>{{.Message}}</p>
</body>
</html>
`))
