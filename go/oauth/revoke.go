package oauth

import (
	"net/http"
)

// revoke serves the RFC 7009 revocation endpoint as the MCP SDK's
// RevocationHandler does. It revokes a token only for the client it was
// issued to, and answers 200 for a token it does not know, as RFC 7009
// section 2.2 requires.
//
// The SDK also requires a client_secret field, even an empty one, from a
// public client, which RFC 7009 and RFC 6749 section 2.3.1 do not; a
// public client that follows them could not revoke its tokens, so this
// endpoint does not require it.
func (p *Provider) revoke(w http.ResponseWriter, r *http.Request) {
	f, err := readForm(r)
	if err != nil {
		bodyFailed(w, err)
		return
	}
	client, err := p.authenticateClient(r.Context(), r, f)
	if err != nil {
		if message, ok := authFailure(err); ok {
			writeJSON(w, http.StatusUnauthorized, tokenErrorBody{Error: "unauthorized_client", Description: message})
			return
		}
		internalError(w)
		return
	}
	var errs fieldErrors
	token, hasToken := f.get("token")
	if !hasToken {
		errs.add("token", msgRequired)
	}
	hint, hasHint := f.get("token_type_hint")
	if hasHint && hint != "access_token" && hint != "refresh_token" {
		errs.add("token_type_hint", literalMessage("access_token", "refresh_token"))
	}
	if len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, tokenErrorBody{Error: "invalid_request", Description: errs.String()})
		return
	}
	if err := p.revokeToken(r, client, token, hint); err != nil {
		internalError(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

// revokeToken looks the token up as an access token and then as a refresh
// token, in the other order when the hint says it is a refresh token, and
// revokes it when it belongs to client.
func (p *Provider) revokeToken(r *http.Request, client *Client, token, hint string) error {
	ctx := r.Context()
	loadAccess := func() (bool, error) {
		access, err := p.backend.LoadAccessToken(ctx, token)
		if err != nil || access == nil {
			return false, err
		}
		if access.ClientID == client.ClientID {
			return true, p.backend.RevokeAccessToken(ctx, access)
		}
		return true, nil
	}
	loadRefresh := func() (bool, error) {
		refresh, err := p.backend.LoadRefreshToken(ctx, client, token)
		if err != nil || refresh == nil {
			return false, err
		}
		if refresh.ClientID == client.ClientID {
			return true, p.backend.RevokeRefreshToken(ctx, refresh)
		}
		return true, nil
	}
	loaders := []func() (bool, error){loadAccess, loadRefresh}
	if hint == "refresh_token" {
		loaders = []func() (bool, error){loadRefresh, loadAccess}
	}
	for _, load := range loaders {
		if found, err := load(); found || err != nil {
			return err
		}
	}
	return nil
}
