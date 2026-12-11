package oauth

import (
	"bytes"
	"context"
	"encoding/json"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A Backend keeps an authorization server's clients, codes, and tokens,
// and decides what an authorization request leads to. The handlers of a
// [Provider] check each request, as the MCP SDK's do, before they call it.
// It is the MCP SDK's OAuthAuthorizationServerProvider. Embed
// [BaseBackend] for the methods with defaults; later versions may add
// methods with defaults there.
//
// A method returns a nil record with a nil error for an unknown client,
// code, or token. A method's error that is not one of this package's
// error types answers the request with 500.
type Backend interface {
	// GetClient returns the client with clientID, or nil.
	GetClient(ctx context.Context, clientID string) (*Client, error)
	// RegisterClient stores a client that dynamic client registration
	// has checked. A [*RegistrationError] refuses it.
	RegisterClient(ctx context.Context, client *Client) error
	// Authorize returns the URL to send the user to for a checked
	// authorization request: the client's redirect URI with a code, or a
	// login or consent page that leads there. An [*AuthorizeError] goes
	// back to the client's redirect URI. A code must carry at least 128
	// bits of entropy (RFC 6749 section 10.10).
	Authorize(ctx context.Context, client *Client, params AuthorizationParams) (string, error)
	// LoadAuthorizationCode returns the code issued to client, or nil.
	LoadAuthorizationCode(ctx context.Context, client *Client, code string) (*AuthorizationCode, error)
	// ExchangeAuthorizationCode redeems a code the token endpoint has
	// checked, PKCE included. It must consume the code so that no second
	// request redeems it, and refuse with a [*TokenError] when another
	// request consumed it first.
	ExchangeAuthorizationCode(ctx context.Context, client *Client, code *AuthorizationCode) (*Token, error)
	// LoadRefreshToken returns the refresh token issued to client, or
	// nil.
	LoadRefreshToken(ctx context.Context, client *Client, token string) (*RefreshToken, error)
	// ExchangeRefreshToken issues new tokens for a refresh token, with
	// scopes, which the token endpoint has checked are among the refresh
	// token's. It should rotate both tokens.
	ExchangeRefreshToken(ctx context.Context, client *Client, token *RefreshToken, scopes []string) (*Token, error)
	// LoadAccessToken returns the access token, or nil when it is not
	// valid.
	LoadAccessToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error)
	// RevokeAccessToken revokes an access token, and should revoke its
	// refresh token with it. Revoking a token that is already gone does
	// nothing.
	RevokeAccessToken(ctx context.Context, token *fastmcp.VerifiedToken) error
	// RevokeRefreshToken revokes a refresh token, and should revoke its
	// access token with it.
	RevokeRefreshToken(ctx context.Context, token *RefreshToken) error
	// ExchangeIdentityAssertion issues an access token for a SEP-990
	// ID-JAG. The token endpoint calls it only when the provider enables
	// identity assertion. It must validate the assertion as RFC 7523
	// section 3 and SEP-990 require: its signature, issuer, expiry, typ
	// oauth-id-jag+jwt, an audience naming this server, a subject, a
	// client_id claim equal to client's, and a jti it has not seen.
	ExchangeIdentityAssertion(ctx context.Context, client *Client, params IdentityAssertionParams) (*Token, error)
}

// BaseBackend gives a [Backend] the MCP SDK's defaults: it refuses the
// JWT bearer grant. Embed it.
type BaseBackend struct{}

// ExchangeIdentityAssertion refuses with unsupported_grant_type.
func (BaseBackend) ExchangeIdentityAssertion(context.Context, *Client, IdentityAssertionParams) (*Token, error) {
	return nil, &TokenError{
		Code:        "unsupported_grant_type",
		Description: "The JWT bearer grant is not supported by this authorization server",
	}
}

// marshalPython encodes v as pydantic's model_dump_json does: compact, and
// without escaping <, >, or &.
func marshalPython(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
