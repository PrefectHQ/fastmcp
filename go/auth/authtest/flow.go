package authtest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"maps"
	"net/http"
	"net/url"
	"time"
)

// TokenOptions shape what an [IDP]'s token endpoint answers.
type TokenOptions struct {
	// Subject is the sub claim of the tokens it issues, by default
	// "alice".
	Subject string
	// Audience is the aud claim of its access tokens, if any. Its ID
	// tokens name the client.
	Audience string
	// Scope is the scope it grants, by default the scope the
	// authorization request asked for.
	Scope string
	// ExpiresIn is the tokens' lifetime in seconds, by default 3600. It is
	// sent as expires_in, unless OmitExpiresIn is set.
	ExpiresIn     int
	OmitExpiresIn bool
	// NoRefresh issues no refresh token.
	NoRefresh bool
	// Claims are more claims for its access and ID tokens.
	Claims map[string]any
	// Extra are more members of its responses.
	Extra map[string]any
}

// flow is the state of the IDP's authorization code flow.
type flow struct {
	opts    TokenOptions
	codes   map[string]grant
	refresh map[string]grant
	revoked []string
}

// grant is what an authorization request asked for.
type grant struct {
	clientID, redirectURI, challenge, scope string
}

func newFlow() flow {
	return flow{codes: map[string]grant{}, refresh: map[string]grant{}}
}

// AuthorizeURL returns the URL of the authorization endpoint. It grants
// every request at once, as a user who signs in and consents would: it
// redirects to the request's redirect_uri with a code and the state.
func (p *IDP) AuthorizeURL() string { return p.URL + authorizePath }

// TokenURL returns the URL of the token endpoint, which redeems the
// codes the authorization endpoint issues, checking the PKCE verifier,
// and rotates refresh tokens: a refresh token works once.
func (p *IDP) TokenURL() string { return p.URL + tokenPath }

// RevocationURL returns the URL of the RFC 7009 revocation endpoint. A
// revoked refresh token stops working; [IDP.Revoked] lists the tokens
// revoked.
func (p *IDP) RevocationURL() string { return p.URL + revocationPath }

// ConfigurationURL returns the URL of the OpenID Connect discovery
// document. Its query names this IDP, since discovery caches are keyed by
// URL, and a later IDP in the same process can get the port of one that
// has closed.
func (p *IDP) ConfigurationURL() string { return p.URL + configurationPath + "?idp=" + p.name }

// SetTokenOptions changes what the token endpoint answers from now on.
func (p *IDP) SetTokenOptions(opts TokenOptions) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flow.opts = opts
}

// Revoked returns the tokens revoked at the revocation endpoint, in the
// order they were.
func (p *IDP) Revoked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.flow.revoked...)
}

// configuration is the IDP's OpenID Connect discovery document.
func (p *IDP) configuration() map[string]any {
	return map[string]any{
		"issuer":                                p.URL,
		"authorization_endpoint":                p.AuthorizeURL(),
		"token_endpoint":                        p.TokenURL(),
		"revocation_endpoint":                   p.RevocationURL(),
		"jwks_uri":                              p.JWKSURI(),
		"introspection_endpoint":                p.IntrospectionURL(),
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	}
}

// authorize grants an authorization request.
func (p *IDP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	target, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || q.Get("response_type") != "code" || q.Get("client_id") == "" || !target.IsAbs() {
		http.Error(w, "invalid authorization request", http.StatusBadRequest)
		return
	}
	code := random()
	p.mu.Lock()
	p.flow.codes[code] = grant{
		clientID:    q.Get("client_id"),
		redirectURI: q.Get("redirect_uri"),
		challenge:   q.Get("code_challenge"),
		scope:       q.Get("scope"),
	}
	p.mu.Unlock()
	params := target.Query()
	params.Set("code", code)
	params.Set("state", q.Get("state"))
	target.RawQuery = params.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound) //nolint:gosec // G710: a fake IDP in tests redirects wherever the test asks
}

// token answers a token request.
func (p *IDP) token(r *http.Request) (int, map[string]any) {
	// Reading the form before taking p.mu keeps a client that sends its
	// body slowly from holding up every other endpoint.
	_ = r.ParseForm()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.clientAllowed(r) {
		return http.StatusUnauthorized, map[string]any{"error": "invalid_client"}
	}
	var g grant
	var ok bool
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		code := r.PostFormValue("code")
		g, ok = p.flow.codes[code]
		delete(p.flow.codes, code)
		ok = ok && g.redirectURI == r.PostFormValue("redirect_uri") && pkceMatches(g.challenge, r.PostFormValue("code_verifier"))
	case "refresh_token":
		token := r.PostFormValue("refresh_token")
		g, ok = p.flow.refresh[token]
		delete(p.flow.refresh, token)
	default:
		return http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"}
	}
	if !ok {
		return http.StatusBadRequest, map[string]any{"error": "invalid_grant"}
	}
	return http.StatusOK, p.issue(g)
}

// pkceMatches reports whether verifier answers an S256 challenge, or
// there was none.
func pkceMatches(challenge, verifier string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return challenge == "" || challenge == base64.RawURLEncoding.EncodeToString(sum[:])
}

// issue returns a token response for g. The caller holds p.mu.
func (p *IDP) issue(g grant) map[string]any {
	opts := p.flow.opts
	subject := opts.Subject
	if subject == "" {
		subject = "alice"
	}
	scope := opts.Scope
	if scope == "" {
		scope = g.scope
	}
	expiresIn := opts.ExpiresIn
	if expiresIn == 0 {
		expiresIn = 3600
	}
	now := time.Now()
	claims := map[string]any{
		"iss": p.URL, "sub": subject, "client_id": g.clientID, "scope": scope,
		"iat": now.Unix(), "exp": now.Add(time.Duration(expiresIn) * time.Second).Unix(),
		"jti": random(),
	}
	maps.Copy(claims, opts.Claims)
	access := maps.Clone(claims)
	if opts.Audience != "" {
		access["aud"] = opts.Audience
	}
	id := maps.Clone(claims)
	id["aud"] = g.clientID
	response := map[string]any{
		"access_token": p.sign(access),
		"id_token":     p.sign(id),
		"token_type":   "Bearer",
		"scope":        scope,
	}
	if !opts.OmitExpiresIn {
		response["expires_in"] = expiresIn
	}
	if !opts.NoRefresh {
		refresh := random()
		p.flow.refresh[refresh] = g
		response["refresh_token"] = refresh
	}
	maps.Copy(response, opts.Extra)
	return response
}

// revoke revokes a token. The endpoint answers 200 for any token, as RFC
// 7009 section 2.2 says.
func (p *IDP) revoke(r *http.Request) {
	token := r.PostFormValue("token")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flow.revoked = append(p.flow.revoked, token)
	delete(p.flow.refresh, token)
}

// random returns an unguessable token.
func random() string {
	return rand.Text()
}
