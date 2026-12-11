package oauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// The collections an [Proxy] keeps its records in, Python FastMCP's
// names, so that a Go proxy and a Python proxy can share a store.
//
//nolint:gosec // These are collection names, not credentials.
const (
	collectionUpstreamTokens = "mcp-upstream-tokens"
	collectionClients        = "mcp-oauth-proxy-clients"
	collectionTransactions   = "mcp-oauth-transactions"
	collectionCodes          = "mcp-authorization-codes"
	collectionJTIMappings    = "mcp-jti-mappings"
	collectionRefreshTokens  = "mcp-refresh-tokens"
	collectionRotated        = "mcp-rotated-refresh-tokens"
	collectionEndedGrants    = "mcp-ended-grants"
	collectionConsentCSRF    = "mcp-consent-csrf-tokens"
)

// An ProxyTransaction is an authorization request an [Proxy] has
// sent on to the upstream identity provider, kept until the provider
// calls back. Its JSON form is Python FastMCP's OAuthTransaction, member
// for member.
type ProxyTransaction struct {
	// TxnID is the transaction's ID, which is the state the upstream
	// provider returns to the callback.
	TxnID             string `json:"txn_id"`
	ClientID          string `json:"client_id"`
	ClientRedirectURI string `json:"client_redirect_uri"`
	// ClientState is the state the client sent, or "".
	ClientState string `json:"client_state"`
	// CodeChallenge is the client's PKCE challenge.
	CodeChallenge       *string `json:"code_challenge"`
	CodeChallengeMethod string  `json:"code_challenge_method"`
	// Scopes are the scopes being authorized: the request's, or the
	// proxy's required scopes when it named none.
	Scopes []string `json:"scopes"`
	// CreatedAt is a Unix time in seconds.
	CreatedAt float64 `json:"created_at"`
	// Resource is the RFC 8707 resource the request is bound to.
	Resource *string `json:"resource"`
	// ProxyCodeVerifier is the PKCE verifier the proxy made for its own
	// request to the upstream provider, or nil when it does not forward
	// PKCE.
	ProxyCodeVerifier *string `json:"proxy_code_verifier"`
	// CSRFToken, CSRFExpiresAt, and ConsentToken belong to the consent
	// page.
	CSRFToken     *string  `json:"csrf_token"`
	CSRFExpiresAt *float64 `json:"csrf_expires_at"`
	ConsentToken  *string  `json:"consent_token"`
}

// An UpstreamTokenSet is the tokens the upstream identity provider issued
// for one grant, which every token the proxy issues for that grant points
// at. The proxy never sends them to a client. Its JSON form is Python
// FastMCP's UpstreamTokenSet, member for member.
type UpstreamTokenSet struct {
	// UpstreamTokenID is the grant's ID.
	UpstreamTokenID string `json:"upstream_token_id"`
	AccessToken     string `json:"access_token"`
	// RefreshToken is nil when the provider issued none.
	RefreshToken *string `json:"refresh_token"`
	// RefreshTokenExpiresAt and ExpiresAt are Unix times in seconds.
	RefreshTokenExpiresAt *float64 `json:"refresh_token_expires_at"`
	ExpiresAt             float64  `json:"expires_at"`
	TokenType             string   `json:"token_type"`
	// Scope is the granted scopes, space-separated.
	Scope string `json:"scope"`
	// ClientID is the MCP client the grant belongs to.
	ClientID  string  `json:"client_id"`
	CreatedAt float64 `json:"created_at"`
	// RawTokenData is the provider's whole token response, merged with
	// each refresh response.
	RawTokenData map[string]any `json:"raw_token_data"`
	// UpstreamClaims are the claims extracted at the latest refresh, or
	// nil before any refresh.
	UpstreamClaims map[string]any `json:"upstream_claims"`
}

// clientCode is a code the proxy issued to a client after the upstream
// provider called back, with the upstream tokens it buys. Python FastMCP's
// ClientCode.
type clientCode struct {
	// Resource and Issuer name the proxy that issued the code, so that
	// another proxy that shares the store refuses it. Python's ClientCode
	// has neither and ignores them, and a code without them, which a
	// Python proxy wrote, is accepted, as Python accepts it.
	Resource            string         `json:"resource,omitempty"`
	Issuer              string         `json:"issuer,omitempty"`
	Code                string         `json:"code"`
	ClientID            string         `json:"client_id"`
	RedirectURI         string         `json:"redirect_uri"`
	CodeChallenge       *string        `json:"code_challenge"`
	CodeChallengeMethod string         `json:"code_challenge_method"`
	Scopes              []string       `json:"scopes"`
	IDPTokens           map[string]any `json:"idp_tokens"`
	ExpiresAt           float64        `json:"expires_at"`
	CreatedAt           float64        `json:"created_at"`
}

// jtiMapping points an issued token's jti at its grant. Python FastMCP's
// JTIMapping.
type jtiMapping struct {
	JTI             string  `json:"jti"`
	UpstreamTokenID string  `json:"upstream_token_id"`
	CreatedAt       float64 `json:"created_at"`
}

// refreshTokenMetadata is what the proxy keeps about a refresh token it
// issued, under the token's SHA-256 hash. Python FastMCP's
// RefreshTokenMetadata.
type refreshTokenMetadata struct {
	ClientID  string   `json:"client_id"`
	Scopes    []string `json:"scopes"`
	ExpiresAt *int64   `json:"expires_at"`
	CreatedAt float64  `json:"created_at"`
}

// rotatedRefreshToken is a refresh token that was exchanged, kept under
// its hash so that presenting it again ends its grant. Python FastMCP's
// RotatedRefreshToken.
type rotatedRefreshToken struct {
	ClientID        string  `json:"client_id"`
	UpstreamTokenID string  `json:"upstream_token_id"`
	RotatedAt       float64 `json:"rotated_at"`
}

// endedGrant marks a grant as ended, under its ID. Deleting the grant's
// upstream tokens is not enough, since a refresh already waiting on the
// provider would write them back. Python FastMCP's EndedGrant.
type endedGrant struct {
	EndedAt float64 `json:"ended_at"`
}

// proxyClient is a client registered with the proxy. Its JSON form is
// Python FastMCP's ProxyDCRClient: the client's metadata and the members
// the proxy adds.
type proxyClient struct {
	Client
	AllowedRedirectURIPatterns []string `json:"allowed_redirect_uri_patterns"`
	CIMDDocument               any      `json:"cimd_document"`
	CIMDFetchedAt              *float64 `json:"cimd_fetched_at"`
}

// MarshalJSON writes the client's members and then the proxy's, as
// pydantic writes a subclass.
func (c proxyClient) MarshalJSON() ([]byte, error) {
	client, err := c.Client.MarshalJSON()
	if err != nil {
		return nil, err
	}
	extra, err := marshalPython(struct {
		AllowedRedirectURIPatterns []string `json:"allowed_redirect_uri_patterns"`
		CIMDDocument               any      `json:"cimd_document"`
		CIMDFetchedAt              *float64 `json:"cimd_fetched_at"`
	}{c.AllowedRedirectURIPatterns, c.CIMDDocument, c.CIMDFetchedAt})
	if err != nil {
		return nil, err
	}
	return append(append(client[:len(client)-1], ','), extra[1:]...), nil
}

// clientStore keeps the proxy's client registrations as Python FastMCP
// does, each a JSON object of the client's members. A store.Collection
// would store a proxyClient wrapped in {"items": ...}, since it writes its
// own JSON, and Python could not read it.
type clientStore struct{ store store.Store }

// Get returns the client registered as clientID, and false when there is
// none.
func (s clientStore) Get(ctx context.Context, clientID string) (proxyClient, bool, error) {
	data, ok, err := s.store.Get(ctx, collectionClients, clientID)
	if err != nil || !ok {
		return proxyClient{}, false, err
	}
	var c proxyClient
	if err := json.Unmarshal(data, &c); err != nil {
		return proxyClient{}, false, fmt.Errorf("oauth: the stored client %q is not valid: %w", clientID, err)
	}
	return c, true, nil
}

// Put stores c as clientID for ttl.
func (s clientStore) Put(ctx context.Context, clientID string, c proxyClient, ttl time.Duration) error {
	data, err := c.MarshalJSON()
	if err != nil {
		return err
	}
	return s.store.Put(ctx, collectionClients, clientID, data, ttl)
}

// pyTime returns t as Python's time.time does.
func pyTime(t time.Time) float64 {
	return float64(t.UnixMicro()) / 1e6
}

// fromPyTime returns the time a Python timestamp names.
func fromPyTime(s float64) time.Time {
	whole, frac := math.Modf(s)
	return time.Unix(int64(whole), int64(frac*1e9))
}

// tokenURLSafe returns n random bytes as URL-safe base64 without
// padding, as Python's secrets.token_urlsafe(n).
func tokenURLSafe(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
