package oauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// tokenErrorBody is the RFC 6749 section 5.2 error response.
type tokenErrorBody struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// grantFields are the members of each grant's request, in the MCP SDK's
// model order, which orders its validation errors.
var grantFields = map[string][]string{
	GrantAuthorizationCode: {"grant_type", "code", "redirect_uri", "client_id", "client_secret", "code_verifier", "resource"},
	GrantRefreshToken:      {"grant_type", "refresh_token", "scope", "client_id", "client_secret", "resource"},
	GrantJWTBearer:         {"grant_type", "assertion", "scope", "client_id", "client_secret", "resource"},
}

// requiredGrantFields are the members each grant's request must have.
var requiredGrantFields = []string{"code", "code_verifier", "refresh_token", "assertion", "client_id"}

// tokenResponse writes a token response or error with the headers RFC 6749
// section 5.1 requires.
func tokenResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, v)
}

// tokenError answers a refused token request. invalid_grant is 401, as the
// MCP spec requires for an invalid or expired grant, and as Python
// FastMCP's TokenHandler answers.
func tokenError(w http.ResponseWriter, code, description string) {
	status := http.StatusBadRequest
	if code == "invalid_grant" {
		status = http.StatusUnauthorized
	}
	tokenResponse(w, status, tokenErrorBody{Error: code, Description: description})
}

// token serves the token endpoint as the MCP SDK's TokenHandler does, with
// Python FastMCP's changes: client authentication failures and invalid
// grants are 401, and the JWT bearer grant does not require a client
// secret.
func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	f, err := readForm(r)
	if err != nil {
		bodyFailed(w, err)
		return
	}
	client, err := p.authenticateClient(r.Context(), r, f)
	if err != nil {
		if message, ok := authFailure(err); ok {
			tokenResponse(w, http.StatusUnauthorized, tokenErrorBody{Error: "invalid_client", Description: message})
			return
		}
		internalError(w)
		return
	}
	if p.opts.IdentityAssertion && f["grant_type"] == GrantJWTBearer {
		p.identityAssertion(w, r, client, f)
		return
	}
	grant, description := validateTokenRequest(f)
	if description != "" {
		tokenError(w, "invalid_request", description)
		return
	}
	if !slices.Contains(client.grantTypes(), grant) {
		tokenError(w, "unsupported_grant_type", "Unsupported grant type (supported grant types are "+pyListRepr(client.grantTypes())+")")
		return
	}
	var tokens *Token
	switch grant {
	case GrantAuthorizationCode:
		tokens, err = p.exchangeCode(r, client, f)
	case GrantRefreshToken:
		tokens, err = p.exchangeRefresh(r, client, f)
	default:
		err = &TokenError{Code: "unsupported_grant_type", Description: "The JWT bearer grant is not supported by this authorization server"}
	}
	p.answerTokens(w, tokens, err)
}

// answerTokens answers with the tokens, or with err: a [TokenError] as the
// client's error, and anything else as 500 without its text.
func (p *Provider) answerTokens(w http.ResponseWriter, tokens *Token, err error) {
	var tokenErr *TokenError
	switch {
	case errors.As(err, &tokenErr):
		tokenError(w, tokenErr.Code, tokenErr.Description)
	case err != nil || tokens == nil:
		internalError(w)
	default:
		tokenResponse(w, http.StatusOK, tokens)
	}
}

// grantTypes returns the client's grant types, with the default when it
// registered none.
func (c *Client) grantTypes() []string {
	if c.GrantTypes == nil {
		return defaultGrantTypes
	}
	return c.GrantTypes
}

// validateTokenRequest checks the form against the grant's model and
// returns the grant type, or the error description the MCP SDK gives.
func validateTokenRequest(f form) (string, string) {
	grant, ok := f.get("grant_type")
	if !ok {
		return "", ": Unable to extract tag using discriminator 'grant_type'"
	}
	fields, known := grantFields[grant]
	if !known {
		return "", ": Input tag '" + grant + "' found using 'grant_type' does not match any of the expected tags: " +
			"'authorization_code', 'refresh_token', 'urn:ietf:params:oauth:grant-type:jwt-bearer'"
	}
	var errs fieldErrors
	for _, field := range fields {
		value, present := f.get(field)
		switch {
		case !present && slices.Contains(requiredGrantFields, field):
			errs.add(grant+"."+field, msgRequired)
		case present && field == "redirect_uri":
			if _, valid := normalizeURL(value); !valid {
				errs.add(grant+"."+field, urlMessage(value))
			}
		}
	}
	return grant, errs.String()
}

// exchangeCode redeems an authorization code (RFC 6749 section 4.1.3), with
// PKCE (RFC 7636 section 4.6).
func (p *Provider) exchangeCode(r *http.Request, client *Client, f form) (*Token, error) {
	code, err := p.backend.LoadAuthorizationCode(r.Context(), client, f["code"])
	if err != nil {
		return nil, err
	}
	// A code issued to another client reads as unknown, so a client
	// cannot learn which codes exist.
	if code == nil || code.ClientID != f["client_id"] {
		return nil, &TokenError{Code: "invalid_grant", Description: "authorization code does not exist"}
	}
	if code.ExpiresAt.Before(time.Now()) {
		return nil, &TokenError{Code: "invalid_grant", Description: "authorization code has expired"}
	}
	// The redirect URI must be the one the authorization request named
	// (RFC 6749 section 10.6), and absent when it named none.
	var expected, presented *string
	if code.RedirectURIProvidedExplicitly {
		expected = &code.RedirectURI
	}
	if raw, ok := f.get("redirect_uri"); ok {
		normalized, _ := normalizeURL(raw)
		presented = &normalized
	}
	if (expected == nil) != (presented == nil) || expected != nil && *expected != *presented {
		return nil, &TokenError{Code: "invalid_request", Description: "redirect_uri did not match the one used when creating auth code"}
	}
	if !verifyPKCE(f["code_verifier"], code.CodeChallenge) {
		return nil, &TokenError{Code: "invalid_grant", Description: "incorrect code_verifier"}
	}
	return p.backend.ExchangeAuthorizationCode(r.Context(), client, code)
}

// verifyPKCE checks an S256 code verifier against its challenge, in
// constant time so the comparison does not reveal how much of a guess
// matched.
func verifyPKCE(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

// exchangeRefresh issues new tokens for a refresh token (RFC 6749 section
// 6), with no scope beyond the refresh token's.
func (p *Provider) exchangeRefresh(r *http.Request, client *Client, f form) (*Token, error) {
	refresh, err := p.backend.LoadRefreshToken(r.Context(), client, f["refresh_token"])
	if err != nil {
		return nil, err
	}
	if refresh == nil || refresh.ClientID != f["client_id"] {
		return nil, &TokenError{Code: "invalid_grant", Description: "refresh token does not exist"}
	}
	if !refresh.ExpiresAt.IsZero() && refresh.ExpiresAt.Before(time.Now()) {
		return nil, &TokenError{Code: "invalid_grant", Description: "refresh token has expired"}
	}
	scopes := refresh.Scopes
	if scope := f["scope"]; scope != "" {
		scopes = strings.Split(scope, " ")
	}
	for _, s := range scopes {
		if !slices.Contains(refresh.Scopes, s) {
			return nil, &TokenError{Code: "invalid_scope", Description: "cannot request scope `" + s + "` not provided by refresh token"}
		}
	}
	return p.backend.ExchangeRefreshToken(r.Context(), client, refresh, scopes)
}

// identityAssertion serves the SEP-990 JWT bearer grant as Python
// FastMCP's TokenHandler does. Unlike the MCP SDK it accepts a public
// client, because the ID-JAG, which the backend validates against a
// trusted issuer, is what grants access; the client must still have
// registered for the grant.
func (p *Provider) identityAssertion(w http.ResponseWriter, r *http.Request, client *Client, f form) {
	if !slices.Contains(client.grantTypes(), GrantJWTBearer) {
		tokenError(w, "unsupported_grant_type", "Unsupported grant type (supported grant types are "+pyListRepr(client.grantTypes())+")")
		return
	}
	if client.TokenEndpointAuthMethod == "none" && !p.opts.IdentityAssertionPublicClients {
		tokenError(w, "unauthorized_client", "The JWT bearer grant requires a confidential client")
		return
	}
	assertion := f["assertion"]
	if assertion == "" {
		tokenError(w, "invalid_request", "Missing assertion")
		return
	}
	resource, ok := p.targetResource(f["resource"])
	if !ok {
		tokenError(w, "invalid_target", "Resource "+f["resource"]+" is not served by this server")
		return
	}
	params := IdentityAssertionParams{Assertion: assertion, Resource: resource}
	if scope := f["scope"]; scope != "" {
		params.Scopes = strings.Split(scope, " ")
	}
	tokens, err := p.backend.ExchangeIdentityAssertion(r.Context(), client, params)
	p.answerTokens(w, tokens, err)
}
