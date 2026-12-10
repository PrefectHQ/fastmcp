package auth

import (
	"context"
	"slices"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A StaticToken is what a [StaticTokenVerifier] returns for one token.
type StaticToken struct {
	// ClientID identifies the client the token belongs to.
	ClientID string
	// Scopes are the scopes the token grants.
	Scopes []string
	// ExpiresAt, when it is not zero, is when the token stops verifying.
	ExpiresAt time.Time
	// Subject is the user the token acts for.
	Subject string
	// Claims are returned as the verified token's claims.
	Claims map[string]any
}

// A StaticTokenVerifier verifies tokens against a fixed table, for
// development and tests: a token verifies when the table holds it, it has
// not expired, and it grants every required scope. It is Python FastMCP's
// StaticTokenVerifier. Never use it in production, where the tokens would
// sit in the program as plain text.
type StaticTokenVerifier struct {
	fastmcp.BaseAuthProvider
	// Tokens maps each token to what it verifies as.
	Tokens map[string]StaticToken
}

// VerifyToken looks token up. A token that is not in the table, has
// expired, or lacks a required scope wraps [fastmcp.ErrInvalidToken].
func (v *StaticTokenVerifier) VerifyToken(_ context.Context, token string) (*fastmcp.VerifiedToken, error) {
	data, ok := v.Tokens[token]
	if !ok {
		return nil, invalid("the token is not known")
	}
	if !data.ExpiresAt.IsZero() && data.ExpiresAt.Before(time.Now()) {
		return nil, invalid("the token has expired")
	}
	for _, scope := range v.Scopes {
		if !slices.Contains(data.Scopes, scope) {
			return nil, invalid("the token lacks the required scope %q", scope)
		}
	}
	scopes := data.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return &fastmcp.VerifiedToken{
		Token:     token,
		ClientID:  data.ClientID,
		Scopes:    scopes,
		ExpiresAt: data.ExpiresAt,
		Subject:   data.Subject,
		Claims:    data.Claims,
	}, nil
}
