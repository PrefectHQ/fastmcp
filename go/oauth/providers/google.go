package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// Google's endpoints, as Python FastMCP's GoogleProvider names them.
const (
	googleAuthorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL     = "https://oauth2.googleapis.com/token"     //nolint:gosec // G101: an endpoint URL, not a credential
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo" //nolint:gosec // G101: an endpoint URL, not a credential
	googleUserInfoURL  = "https://www.googleapis.com/oauth2/v2/userinfo"
)

// googleScopeAliases are the short scope names Google accepts in an
// authorization request, and the full URIs its token responses and
// tokeninfo name them by.
var googleScopeAliases = map[string]string{
	"email":   "https://www.googleapis.com/auth/userinfo.email",
	"profile": "https://www.googleapis.com/auth/userinfo.profile",
}

// googleNormalizeScopes returns scopes with each short name replaced by
// its full URI, so that a scope compares equal in either form.
func googleNormalizeScopes(scopes []string) []string {
	if scopes == nil {
		return nil
	}
	out := make([]string, len(scopes))
	for i, s := range scopes {
		if full, ok := googleScopeAliases[s]; ok {
			s = full
		}
		out[i] = s
	}
	return out
}

// googleHeaders are the headers of every request to Google's APIs.
var googleHeaders = map[string]string{"User-Agent": "FastMCP-Google-OAuth"}

// GoogleVerifierOptions configure a [GoogleTokenVerifier].
type GoogleVerifierOptions struct {
	// RequiredScopes are the scopes every token must grant, such as
	// openid. The short names email and profile stand for their full
	// URIs, https://www.googleapis.com/auth/userinfo.email and
	// https://www.googleapis.com/auth/userinfo.profile, which Google's
	// tokeninfo reports.
	RequiredScopes []string
	// Audience lists the OAuth client IDs a token may have been issued
	// to. Empty accepts a token issued to any Google OAuth client, which
	// suits only a verifier whose tokens come from a flow of your own, as
	// in [NewGoogle], which sets it to the client ID.
	Audience []string
	// Timeout bounds each request to Google's APIs, by default 10
	// seconds.
	Timeout time.Duration
	// CacheTTL, when set, keeps a successful verification this long, so
	// the verifier does not call Google on every request. Zero, the
	// default, calls it every time.
	CacheTTL time.Duration
	// MaxCacheSize caps the verifications kept. Zero means 10,000.
	MaxCacheSize int
	// TokenInfoURL and UserInfoURL are Google's tokeninfo and v2
	// userinfo endpoints, by default
	// https://oauth2.googleapis.com/tokeninfo and
	// https://www.googleapis.com/oauth2/v2/userinfo.
	TokenInfoURL string
	UserInfoURL  string
	// HTTPClient calls Google's APIs in place of a client with Timeout
	// that follows no redirects.
	HTTPClient *http.Client
	// Logger receives why Google could not verify a token. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A GoogleTokenVerifier verifies Google OAuth access tokens, which are
// opaque, with Google's tokeninfo endpoint, which reports the client ID
// the token was issued to (aud), its scopes, its subject, and its expiry.
// It then reads the user's profile from the v2 userinfo endpoint. It is
// Python FastMCP's GoogleTokenVerifier.
//
// When Google answers with a server error or a rate limit, or cannot be
// reached, VerifyToken returns an error that does not wrap
// [fastmcp.ErrInvalidToken], so the client keeps its token.
type GoogleTokenVerifier struct {
	fastmcp.BaseAuthProvider
	opts   GoogleVerifierOptions
	client *http.Client
	cache  *tokenCache
	logger *slog.Logger
}

// NewGoogleTokenVerifier returns a verifier for opts.
func NewGoogleTokenVerifier(opts GoogleVerifierOptions) *GoogleTokenVerifier {
	opts.RequiredScopes = googleNormalizeScopes(opts.RequiredScopes)
	if opts.TokenInfoURL == "" {
		opts.TokenInfoURL = googleTokenInfoURL
	}
	if opts.UserInfoURL == "" {
		opts.UserInfoURL = googleUserInfoURL
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &GoogleTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: opts.RequiredScopes},
		opts:             opts,
		client:           apiClient(opts.HTTPClient, opts.Timeout),
		cache:            newTokenCache(opts.CacheTTL, opts.MaxCacheSize),
		logger:           logger,
	}
}

// googleTokenInfo is the part of a tokeninfo response the verifier reads.
type googleTokenInfo struct {
	Aud           string `json:"aud"`
	Sub           string `json:"sub"`
	Scope         string `json:"scope"`
	Email         any    `json:"email"`
	EmailVerified any    `json:"email_verified"`
	ExpiresIn     any    `json:"expires_in"`
}

// VerifyToken verifies token with Google's tokeninfo endpoint. The
// verified token's subject and client ID are the Google user's ID, its
// scopes are the token's, and its claims hold sub, aud, email,
// email_verified, name, picture, given_name, family_name, locale, and
// google_user_data, the whole userinfo response, or nil without one.
func (v *GoogleTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if cached, ok := v.cache.get(token); ok {
		return cached, nil
	}
	now := time.Now()
	resp, err := getWithToken(ctx, v.client, v.opts.TokenInfoURL, token, googleHeaders)
	if err != nil {
		v.logger.Warn("Google token verification unavailable", "error", err)
		return nil, errUnavailable("Google", "a transport error")
	}
	switch {
	case resp.status >= 500, resp.status == http.StatusTooManyRequests:
		v.logger.Warn("Google token verification unavailable", "status", resp.status)
		return nil, errUnavailable("Google", "HTTP %d", resp.status)
	case resp.status != http.StatusOK:
		return nil, fmt.Errorf("%w: Google answered %d", fastmcp.ErrInvalidToken, resp.status)
	}
	var info googleTokenInfo
	if err := json.Unmarshal(resp.body, &info); err != nil {
		v.logger.Warn("Google tokeninfo returned an invalid response", "error", err)
		return nil, errUnavailable("Google", "an invalid tokeninfo response")
	}
	switch {
	case info.Aud == "":
		return nil, fmt.Errorf("%w: the Google token names no audience", fastmcp.ErrInvalidToken)
	case len(v.opts.Audience) > 0 && !slices.Contains(v.opts.Audience, info.Aud):
		return nil, fmt.Errorf("%w: the Google token was issued to another client", fastmcp.ErrInvalidToken)
	case info.Sub == "":
		return nil, fmt.Errorf("%w: the Google token names no subject", fastmcp.ErrInvalidToken)
	}
	scopes := splitScopes(info.Scope)
	if !hasScopes(scopes, v.opts.RequiredScopes) {
		return nil, fmt.Errorf("%w: the Google token lacks a required scope", fastmcp.ErrInvalidToken)
	}
	var expiresAt time.Time
	if seconds, ok := googleSeconds(info.ExpiresIn); ok {
		expiresAt = now.Add(time.Duration(seconds) * time.Second)
	}
	user := v.userInfo(ctx, token)
	var userData any
	if len(user) > 0 {
		userData = user
	}
	verified := &fastmcp.VerifiedToken{
		Token:     token,
		ClientID:  info.Sub,
		Scopes:    scopes,
		ExpiresAt: expiresAt,
		Subject:   info.Sub,
		Claims: map[string]any{
			"sub":              info.Sub,
			"aud":              info.Aud,
			"email":            googleOr(info.Email, user["email"]),
			"email_verified":   googleOr(info.EmailVerified, user["verified_email"]),
			"name":             user["name"],
			"picture":          user["picture"],
			"given_name":       user["given_name"],
			"family_name":      user["family_name"],
			"locale":           user["locale"],
			"google_user_data": userData,
		},
	}
	v.cache.put(token, verified)
	return verified, nil
}

// userInfo returns the user's profile, or nil when Google does not give
// it, which leaves the profile claims empty, as in Python.
func (v *GoogleTokenVerifier) userInfo(ctx context.Context, token string) map[string]any {
	resp, err := getWithToken(ctx, v.client, v.opts.UserInfoURL, token, googleHeaders)
	if err != nil || resp.status != http.StatusOK {
		return nil
	}
	var user map[string]any
	_ = json.Unmarshal(resp.body, &user)
	return user
}

// googleSeconds reads tokeninfo's expires_in, which Google sends as a
// string of digits, or a JSON number.
func googleSeconds(v any) (int64, bool) {
	switch n := v.(type) {
	case string:
		seconds, err := strconv.ParseInt(n, 10, 64)
		return seconds, err == nil
	case float64:
		return int64(n), true
	}
	return 0, false
}

// googleOr returns a, or b when a is empty, as Python's "or" does for the
// values tokeninfo and userinfo hold.
func googleOr(a, b any) any {
	switch a {
	case nil, "", false:
		return b
	}
	return a
}

// GoogleOptions configure [NewGoogle].
type GoogleOptions struct {
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the Google OAuth client's, and BaseURL is
	// required. The secret may be empty for a public client, with a JWT
	// signing key. The upstream endpoints default to Google's,
	// TokenVerifier to a [GoogleTokenVerifier] for the client ID, and
	// ExtraAuthorizeParams to access_type=offline and prompt=consent,
	// under the caller's own, so that Google issues a refresh token. The
	// short scope names email and profile in ValidScopes stand for their
	// full URIs.
	Proxy oauth.ProxyOptions
	// RequiredScopes are the Google scopes every token must grant, by
	// default openid. The short names email and profile stand for their
	// full URIs.
	RequiredScopes []string
	// Verifier configures the default verifier. Its RequiredScopes are
	// RequiredScopes, and its Audience, by default, the client ID.
	Verifier GoogleVerifierOptions
}

// NewGoogle returns an [oauth.Proxy] in front of Google: Python FastMCP's
// GoogleProvider.
func NewGoogle(opts GoogleOptions) (*oauth.Proxy, error) {
	proxy := opts.Proxy
	if err := requireField("Google", "an UpstreamClientID", proxy.UpstreamClientID); err != nil {
		return nil, err
	}
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = googleAuthorizeURL
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = googleTokenURL
	}
	if proxy.TokenVerifier == nil {
		verifierOpts := opts.Verifier
		verifierOpts.RequiredScopes = opts.RequiredScopes
		if verifierOpts.RequiredScopes == nil {
			verifierOpts.RequiredScopes = []string{"openid"}
		}
		// Pinning the audience to the client ID refuses a token another
		// OAuth client got for the same user.
		if verifierOpts.Audience == nil {
			verifierOpts.Audience = []string{proxy.UpstreamClientID}
		}
		if verifierOpts.Logger == nil {
			verifierOpts.Logger = proxy.Logger
		}
		proxy.TokenVerifier = NewGoogleTokenVerifier(verifierOpts)
	}
	proxy.ValidScopes = googleNormalizeScopes(proxy.ValidScopes)
	proxy.ExtraAuthorizeParams = mergeParams(map[string]string{"access_type": "offline", "prompt": "consent"}, proxy.ExtraAuthorizeParams)
	return oauth.NewProxy(proxy)
}
