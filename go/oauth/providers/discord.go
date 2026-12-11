package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// Discord's endpoints, as Python FastMCP's DiscordProvider names them.
const (
	discordAuthorizeURL = "https://discord.com/oauth2/authorize"
	discordTokenURL     = "https://discord.com/api/oauth2/token" //nolint:gosec // G101: an endpoint URL, not a credential
	discordAPIURL       = "https://discord.com/api"
)

// discordHeaders are the headers of every request to Discord's API.
var discordHeaders = map[string]string{"User-Agent": "FastMCP-Discord-OAuth"}

// DiscordVerifierOptions configure a [DiscordTokenVerifier].
type DiscordVerifierOptions struct {
	// ExpectedClientID is the Discord application's client ID. A token
	// issued to another application is refused. Required.
	ExpectedClientID string
	// RequiredScopes are the scopes every token must grant, such as
	// identify or email.
	RequiredScopes []string
	// Timeout bounds each request to Discord's API, by default 10
	// seconds.
	Timeout time.Duration
	// APIURL is Discord's API, by default https://discord.com/api.
	APIURL string
	// HTTPClient calls Discord's API in place of a client with Timeout
	// that follows no redirects.
	HTTPClient *http.Client
	// Logger receives why Discord could not verify a token. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A DiscordTokenVerifier verifies Discord OAuth tokens, which are
// opaque, with Discord's /oauth2/@me endpoint, which reports the
// application the token was issued to, its scopes, its expiry, and the
// user. It is Python FastMCP's DiscordTokenVerifier.
//
// When Discord answers with a server error or a rate limit, or cannot be
// reached, VerifyToken returns an error that does not wrap
// [fastmcp.ErrInvalidToken], so the client keeps its token.
type DiscordTokenVerifier struct {
	fastmcp.BaseAuthProvider
	opts   DiscordVerifierOptions
	client *http.Client
	logger *slog.Logger
}

// NewDiscordTokenVerifier returns a verifier for opts, or an error when
// ExpectedClientID is missing.
func NewDiscordTokenVerifier(opts DiscordVerifierOptions) (*DiscordTokenVerifier, error) {
	if err := requireField("Discord", "an ExpectedClientID", opts.ExpectedClientID); err != nil {
		return nil, err
	}
	if opts.APIURL == "" {
		opts.APIURL = discordAPIURL
	}
	opts.APIURL = strings.TrimSuffix(opts.APIURL, "/")
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &DiscordTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: opts.RequiredScopes},
		opts:             opts,
		client:           apiClient(opts.HTTPClient, opts.Timeout),
		logger:           logger,
	}, nil
}

// discordTokenInfo is the part of an /oauth2/@me response the verifier
// reads.
type discordTokenInfo struct {
	Expires     string         `json:"expires"`
	Scopes      []string       `json:"scopes"`
	User        map[string]any `json:"user"`
	Application struct {
		ID any `json:"id"`
	} `json:"application"`
}

// VerifyToken verifies token with Discord's API. The verified token's
// client ID is the application's, its subject is the Discord user's ID,
// and its claims hold sub, username, discriminator, avatar, email,
// verified, locale, discord_user, and discord_token_info, the whole
// response.
func (v *DiscordTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	resp, err := getWithToken(ctx, v.client, v.opts.APIURL+"/oauth2/@me", token, discordHeaders)
	if err != nil {
		v.logger.Warn("Discord token verification unavailable", "error", err)
		return nil, errUnavailable("Discord", "a transport error")
	}
	switch {
	case resp.status >= 500, resp.status == http.StatusTooManyRequests:
		v.logger.Warn("Discord token verification unavailable", "status", resp.status)
		return nil, errUnavailable("Discord", "HTTP %d", resp.status)
	case resp.status != http.StatusOK:
		return nil, fmt.Errorf("%w: Discord answered %d", fastmcp.ErrInvalidToken, resp.status)
	}
	var info discordTokenInfo
	var raw map[string]any
	if json.Unmarshal(resp.body, &info) != nil || json.Unmarshal(resp.body, &raw) != nil {
		v.logger.Warn("Discord returned an invalid token response")
		return nil, errUnavailable("Discord", "an invalid response")
	}
	var expiresAt time.Time
	if info.Expires != "" {
		expiresAt, err = time.Parse(time.RFC3339Nano, info.Expires)
		if err != nil {
			return nil, fmt.Errorf("%w: Discord named an expiry that does not parse", fastmcp.ErrInvalidToken)
		}
		// Discord's expiry has a fraction of a second, and Python compares
		// whole seconds.
		expiresAt = expiresAt.Truncate(time.Second)
		if !expiresAt.After(time.Now().Truncate(time.Second)) {
			return nil, fmt.Errorf("%w: the Discord token has expired", fastmcp.ErrInvalidToken)
		}
	}
	if !hasScopes(info.Scopes, v.opts.RequiredScopes) {
		return nil, fmt.Errorf("%w: the Discord token lacks a required scope", fastmcp.ErrInvalidToken)
	}
	clientID := "unknown"
	if info.Application.ID != nil {
		clientID = jsonString(info.Application.ID)
	}
	if clientID != v.opts.ExpectedClientID {
		return nil, fmt.Errorf("%w: the Discord token was issued to another application", fastmcp.ErrInvalidToken)
	}
	user := info.User
	if user == nil {
		user = map[string]any{}
	}
	subject, _ := user["id"].(string)
	return &fastmcp.VerifiedToken{
		Token:     token,
		ClientID:  clientID,
		Scopes:    info.Scopes,
		ExpiresAt: expiresAt,
		Subject:   subject,
		Claims: map[string]any{
			"sub":                user["id"],
			"username":           user["username"],
			"discriminator":      user["discriminator"],
			"avatar":             user["avatar"],
			"email":              user["email"],
			"verified":           user["verified"],
			"locale":             user["locale"],
			"discord_user":       user,
			"discord_token_info": raw,
		},
	}, nil
}

// DiscordOptions configure [NewDiscord].
type DiscordOptions struct {
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the Discord application's, and BaseURL is
	// required. The upstream endpoints default to Discord's, and
	// TokenVerifier to a [DiscordTokenVerifier] for the client ID.
	Proxy oauth.ProxyOptions
	// RequiredScopes are the Discord scopes every token must grant, by
	// default identify.
	RequiredScopes []string
	// Verifier configures the default verifier. Its RequiredScopes are
	// RequiredScopes, and its ExpectedClientID the client ID.
	Verifier DiscordVerifierOptions
}

// NewDiscord returns an [oauth.Proxy] in front of Discord: Python
// FastMCP's DiscordProvider.
func NewDiscord(opts DiscordOptions) (*oauth.Proxy, error) {
	proxy := opts.Proxy
	if err := requireField("Discord", "an UpstreamClientID", proxy.UpstreamClientID); err != nil {
		return nil, err
	}
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = discordAuthorizeURL
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = discordTokenURL
	}
	if proxy.TokenVerifier == nil {
		verifierOpts := opts.Verifier
		verifierOpts.ExpectedClientID = proxy.UpstreamClientID
		verifierOpts.RequiredScopes = opts.RequiredScopes
		if verifierOpts.RequiredScopes == nil {
			verifierOpts.RequiredScopes = []string{"identify"}
		}
		if verifierOpts.Logger == nil {
			verifierOpts.Logger = proxy.Logger
		}
		// The client ID is set, which is all NewDiscordTokenVerifier
		// checks.
		proxy.TokenVerifier = must.Value(NewDiscordTokenVerifier(verifierOpts))
	}
	return oauth.NewProxy(proxy)
}
