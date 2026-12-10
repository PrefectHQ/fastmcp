package auth

import (
	"context"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A DebugTokenVerifier accepts any token that Validate accepts, for tests,
// development, and opaque tokens with no introspection endpoint. It is
// Python FastMCP's DebugTokenVerifier. It checks nothing else, so use it
// only where you understand what it lets in.
type DebugTokenVerifier struct {
	fastmcp.BaseAuthProvider
	// Validate reports whether a token is valid. Nil accepts every token
	// that is not empty.
	Validate func(ctx context.Context, token string) bool
	// ClientID is the client ID of every token, by default debug-client.
	ClientID string
	// GrantedScopes are the scopes of every token.
	GrantedScopes []string
}

// VerifyToken accepts token when it is not blank and Validate accepts it.
// The verified token never expires, and its claims hold the token.
func (v *DebugTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if strings.TrimSpace(token) == "" {
		return nil, invalid("the token is empty")
	}
	if v.Validate != nil && !v.Validate(ctx, token) {
		return nil, invalid("the token did not validate")
	}
	client := v.ClientID
	if client == "" {
		client = "debug-client"
	}
	scopes := v.GrantedScopes
	if scopes == nil {
		scopes = []string{}
	}
	return &fastmcp.VerifiedToken{Token: token, ClientID: client, Scopes: scopes, Claims: map[string]any{"token": token}}, nil
}
