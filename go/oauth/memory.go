package oauth

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/store"
)

// The lifetimes a [StoreBackend] gives what it issues, Python FastMCP's
// InMemoryOAuthProvider defaults.
const (
	DefaultAuthorizationCodeLifetime = 5 * time.Minute
	DefaultAccessTokenLifetime       = time.Hour
)

// StoreBackendOptions configure a [StoreBackend].
type StoreBackendOptions struct {
	// AuthorizationCodeLifetime is how long a code may be redeemed, by
	// default [DefaultAuthorizationCodeLifetime].
	AuthorizationCodeLifetime time.Duration
	// AccessTokenLifetime is how long an access token lasts, by default
	// [DefaultAccessTokenLifetime].
	AccessTokenLifetime time.Duration
	// RefreshTokenLifetime is how long a refresh token lasts. Zero means
	// it does not expire.
	RefreshTokenLifetime time.Duration
	// Now returns the current time, by default time.Now.
	Now func() time.Time
}

// A StoreBackend is a [Backend] that keeps clients, codes, and tokens in a
// [store.Store], and authorizes every request without asking anyone. It
// is Python FastMCP's InMemoryOAuthProvider, for tests and development;
// over a shared store, several replicas serve the same clients.
//
// It keeps a code or token under its SHA-256 hash, and its record leaves
// the code or token out, and it keeps only the hash of a client secret, so
// the store never holds a usable credential.
//
// A code redeemed a second time revokes the tokens it bought, and a
// rotated refresh token presented again revokes the tokens that replaced
// it, as RFC 6749 section 4.1.2 and RFC 9700 section 4.14.2 recommend:
// either means someone else holds a copy. Redeeming a code and rotating a refresh token
// delete it with [store.Store.Delete], which only one caller wins, so a
// code or refresh token is used once even when two replicas race.
type StoreBackend struct {
	BaseBackend
	opts    StoreBackendOptions
	clients store.Collection[clientRecord]
	codes   store.Collection[AuthorizationCode]
	access  store.Collection[accessRecord]
	refresh store.Collection[refreshRecord]
	// spent maps the hash of a redeemed code or a rotated refresh token
	// to the tokens that replaced it, for reuse detection.
	spent store.Collection[tokenPair]
}

// clientRecord is a client with its secret replaced by the secret's hash.
type clientRecord struct {
	Client       Client `json:"client"`
	SecretSHA256 string `json:"secret_sha256,omitempty"`
}

// tokenPair is the hashes of an access token and its refresh token.
type tokenPair struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh"`
}

// spentTokenMemory is how long a rotated refresh token that never expires
// is remembered for reuse detection.
const spentTokenMemory = 30 * 24 * time.Hour

// maxReuseChain bounds how many rotations reuse detection follows.
const maxReuseChain = 1000

// accessRecord is an access token and the hash of its refresh token.
type accessRecord struct {
	Token   fastmcp.VerifiedToken `json:"token"`
	Refresh string                `json:"refresh,omitempty"`
}

// refreshRecord is a refresh token and the hash of its access token.
type refreshRecord struct {
	Token  RefreshToken `json:"token"`
	Access string       `json:"access,omitempty"`
}

// NewStoreBackend returns a backend that keeps its records in s.
func NewStoreBackend(s store.Store, opts StoreBackendOptions) *StoreBackend {
	if opts.AuthorizationCodeLifetime <= 0 {
		opts.AuthorizationCodeLifetime = DefaultAuthorizationCodeLifetime
	}
	if opts.AccessTokenLifetime <= 0 {
		opts.AccessTokenLifetime = DefaultAccessTokenLifetime
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &StoreBackend{
		opts:    opts,
		clients: store.NewCollection[clientRecord](s, "oauth-clients"),
		codes:   store.NewCollection[AuthorizationCode](s, "oauth-authorization-codes"),
		access:  store.NewCollection[accessRecord](s, "oauth-access-tokens"),
		refresh: store.NewCollection[refreshRecord](s, "oauth-refresh-tokens"),
		spent:   store.NewCollection[tokenPair](s, "oauth-spent-tokens"),
	}
}

// NewInMemoryProvider returns a provider over a [StoreBackend] in memory,
// Python FastMCP's InMemoryOAuthProvider. Its BaseURL defaults to
// http://localhost:8000, the address a server runs at by default.
func NewInMemoryProvider(opts Options) (*Provider, error) {
	if opts.BaseURL == "" {
		opts.BaseURL = "http://localhost:8000"
	}
	return NewProvider(NewStoreBackend(store.NewMemory(), StoreBackendOptions{}), opts)
}

// hashed is the key a credential is stored under.
func hashed(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

// GetClient returns the client, or nil. A client with a secret comes back
// with ClientSecretSHA256 in place of ClientSecret.
func (b *StoreBackend) GetClient(ctx context.Context, clientID string) (*Client, error) {
	record, ok, err := b.clients.Get(ctx, clientID)
	if !ok || err != nil {
		return nil, err
	}
	client := record.Client
	client.ClientSecretSHA256 = record.SecretSHA256
	return &client, nil
}

// RegisterClient stores the client, replacing one with the same ID. It
// keeps the hash of the client's secret, not the secret.
func (b *StoreBackend) RegisterClient(ctx context.Context, client *Client) error {
	record := clientRecord{Client: *client, SecretSHA256: client.ClientSecretSHA256}
	if client.ClientSecret != "" {
		record.SecretSHA256 = hashed(client.ClientSecret)
		record.Client.ClientSecret = ""
	}
	return b.clients.Put(ctx, client.ClientID, record, store.NoExpiry)
}

// Authorize issues a code at once and returns the redirect that carries
// it, with the requested scopes the client registered. A client must be
// stored here unless the provider resolved it from its CIMD document.
func (b *StoreBackend) Authorize(ctx context.Context, client *Client, params AuthorizationParams) (string, error) {
	registered, err := b.GetClient(ctx, client.ClientID)
	if err != nil {
		return "", err
	}
	if registered == nil && client.CIMD == nil {
		return "", &AuthorizeError{Code: "unauthorized_client", Description: "Client '" + client.ClientID + "' not registered."}
	}
	scopes := []string{}
	for _, s := range params.Scopes {
		if client.Scope == "" || slices.Contains(strings.Fields(client.Scope), s) {
			scopes = append(scopes, s)
		}
	}
	code := AuthorizationCode{
		Code:                          randomHex(),
		Scopes:                        scopes,
		ExpiresAt:                     b.opts.Now().Add(b.opts.AuthorizationCodeLifetime),
		ClientID:                      client.ClientID,
		CodeChallenge:                 params.CodeChallenge,
		RedirectURI:                   params.RedirectURI,
		RedirectURIProvidedExplicitly: params.RedirectURIProvidedExplicitly,
		Resource:                      params.Resource,
	}
	stored := code
	stored.Code = ""
	if err := b.codes.Put(ctx, hashed(code.Code), stored, b.opts.AuthorizationCodeLifetime); err != nil {
		return "", err
	}
	query := []queryParam{{"code", code.Code}}
	if params.State != "" {
		query = append(query, queryParam{"state", params.State})
	}
	return constructRedirectURI(params.RedirectURI, query), nil
}

// LoadAuthorizationCode returns the code when it was issued to client and
// has not expired. A code that was already redeemed revokes the tokens it
// bought.
func (b *StoreBackend) LoadAuthorizationCode(ctx context.Context, client *Client, code string) (*AuthorizationCode, error) {
	record, ok, err := b.codes.Get(ctx, hashed(code))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, b.revokeSpent(ctx, hashed(code))
	}
	if record.ClientID != client.ClientID || record.ExpiresAt.Before(b.opts.Now()) {
		return nil, nil
	}
	record.Code = code
	return &record, nil
}

// ExchangeAuthorizationCode consumes the code and issues an access token
// and a refresh token with its scopes. Only the first of several requests
// that present the same code consumes it.
func (b *StoreBackend) ExchangeAuthorizationCode(ctx context.Context, client *Client, code *AuthorizationCode) (*Token, error) {
	consumed, err := b.codes.Delete(ctx, hashed(code.Code))
	if err != nil {
		return nil, err
	}
	if !consumed {
		return nil, &TokenError{Code: "invalid_grant", Description: "Authorization code not found or already used."}
	}
	tokens, err := b.issue(ctx, client, code.Scopes, code.Resource, code.Subject)
	if err != nil {
		return nil, err
	}
	return tokens, b.spend(ctx, hashed(code.Code), tokens, b.opts.AuthorizationCodeLifetime)
}

// spend remembers that the code or refresh token with key was replaced by
// tokens, for ttl.
func (b *StoreBackend) spend(ctx context.Context, key string, tokens *Token, ttl time.Duration) error {
	return b.spent.Put(ctx, key, tokenPair{Access: hashed(tokens.AccessToken), Refresh: hashed(tokens.RefreshToken)}, ttl)
}

// revokeSpent revokes the tokens that replaced the spent code or refresh
// token with key, and the tokens that replaced those in turn, when it was
// spent; a code or token that was never issued revokes nothing.
//
// It deletes each spent record once it has revoked what the record names,
// so presenting the same spent code or token again costs one lookup
// rather than another walk of the chain.
func (b *StoreBackend) revokeSpent(ctx context.Context, key string) error {
	for range maxReuseChain {
		pair, ok, err := b.spent.Get(ctx, key)
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		if err := b.revokePair(ctx, pair.Access, pair.Refresh); err != nil {
			return err
		}
		if _, err := b.spent.Delete(ctx, key); err != nil {
			return err
		}
		key = pair.Refresh
	}
	return nil
}

// LoadRefreshToken returns the refresh token when it was issued to client
// and has not expired.
//
// A refresh token that was already rotated revokes the tokens that
// replaced it.
func (b *StoreBackend) LoadRefreshToken(ctx context.Context, client *Client, token string) (*RefreshToken, error) {
	record, ok, err := b.refresh.Get(ctx, hashed(token))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, b.revokeSpent(ctx, hashed(token))
	}
	if record.Token.ClientID != client.ClientID {
		return nil, nil
	}
	if !record.Token.ExpiresAt.IsZero() && record.Token.ExpiresAt.Before(b.opts.Now()) {
		return nil, b.revokePair(ctx, record.Access, hashed(token))
	}
	record.Token.Token = token
	return &record.Token, nil
}

// ExchangeRefreshToken rotates the refresh token: it revokes it and its
// access token, and issues both again with scopes. Only the first of
// several requests that present the same refresh token rotates it.
func (b *StoreBackend) ExchangeRefreshToken(ctx context.Context, client *Client, token *RefreshToken, scopes []string) (*Token, error) {
	for _, s := range scopes {
		if !slices.Contains(token.Scopes, s) {
			return nil, &TokenError{Code: "invalid_scope", Description: "Requested scopes exceed those authorized by the refresh token."}
		}
	}
	key := hashed(token.Token)
	record, ok, err := b.refresh.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	rotated, err := b.refresh.Delete(ctx, key)
	if err != nil {
		return nil, err
	}
	if !ok || !rotated {
		return nil, &TokenError{Code: "invalid_grant", Description: "refresh token does not exist"}
	}
	if _, err = b.access.Delete(ctx, record.Access); err != nil {
		return nil, err
	}
	tokens, err := b.issue(ctx, client, scopes, token.Resource, token.Subject)
	if err != nil {
		return nil, err
	}
	return tokens, b.spend(ctx, key, tokens, cmp.Or(b.opts.RefreshTokenLifetime, spentTokenMemory))
}

// LoadAccessToken returns the access token when it has not expired. An
// expired one is deleted, and its refresh token kept, so the client can
// still refresh.
func (b *StoreBackend) LoadAccessToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	key := hashed(token)
	record, ok, err := b.access.Get(ctx, key)
	if !ok || err != nil {
		return nil, err
	}
	if record.Token.ExpiresAt.Before(b.opts.Now()) {
		return nil, b.revokePair(ctx, key, "")
	}
	record.Token.Token = token
	return &record.Token, nil
}

// RevokeAccessToken revokes the access token and its refresh token.
func (b *StoreBackend) RevokeAccessToken(ctx context.Context, token *fastmcp.VerifiedToken) error {
	key := hashed(token.Token)
	record, _, err := b.access.Get(ctx, key)
	if err != nil {
		return err
	}
	return b.revokePair(ctx, key, record.Refresh)
}

// RevokeRefreshToken revokes the refresh token and its access token.
func (b *StoreBackend) RevokeRefreshToken(ctx context.Context, token *RefreshToken) error {
	key := hashed(token.Token)
	record, _, err := b.refresh.Get(ctx, key)
	if err != nil {
		return err
	}
	return b.revokePair(ctx, record.Access, key)
}

// revokePair deletes an access token and a refresh token by their keys,
// either of which may be "".
func (b *StoreBackend) revokePair(ctx context.Context, accessKey, refreshKey string) error {
	if accessKey != "" {
		if _, err := b.access.Delete(ctx, accessKey); err != nil {
			return err
		}
	}
	if refreshKey != "" {
		if _, err := b.refresh.Delete(ctx, refreshKey); err != nil {
			return err
		}
	}
	return nil
}

// issue stores a new access token and refresh token for client and
// returns them.
func (b *StoreBackend) issue(ctx context.Context, client *Client, scopes []string, resource, subject string) (*Token, error) {
	if scopes == nil {
		scopes = []string{}
	}
	now := b.opts.Now()
	accessToken, refreshToken := randomHex(), randomHex()
	accessKey, refreshKey := hashed(accessToken), hashed(refreshToken)
	access := accessRecord{
		Token: fastmcp.VerifiedToken{
			Token:     accessToken,
			ClientID:  client.ClientID,
			Scopes:    scopes,
			ExpiresAt: now.Add(b.opts.AccessTokenLifetime),
			Resource:  resource,
			Subject:   subject,
		},
		Refresh: refreshKey,
	}
	refresh := refreshRecord{
		Token:  RefreshToken{Token: refreshToken, ClientID: client.ClientID, Scopes: scopes, Resource: resource, Subject: subject},
		Access: accessKey,
	}
	refreshTTL := store.NoExpiry
	if b.opts.RefreshTokenLifetime > 0 {
		refresh.Token.ExpiresAt = now.Add(b.opts.RefreshTokenLifetime)
		refreshTTL = b.opts.RefreshTokenLifetime
	}
	// The records leave the tokens out; the loaders put back the one the
	// client presented.
	access.Token.Token, refresh.Token.Token = "", ""
	if err := b.access.Put(ctx, accessKey, access, b.opts.AccessTokenLifetime); err != nil {
		return nil, err
	}
	if err := b.refresh.Put(ctx, refreshKey, refresh, refreshTTL); err != nil {
		return nil, err
	}
	return &Token{
		AccessToken:  accessToken,
		ExpiresIn:    int(b.opts.AccessTokenLifetime / time.Second),
		Scopes:       scopes,
		RefreshToken: refreshToken,
	}, nil
}
