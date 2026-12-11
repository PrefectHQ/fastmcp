package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// GitHub's endpoints, as Python FastMCP's GitHubProvider names them.
const (
	githubAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubTokenURL     = "https://github.com/login/oauth/access_token" //nolint:gosec // G101: an endpoint URL, not a credential
	githubAPIURL       = "https://api.github.com"
)

// GitHubVerifierOptions configure a [GitHubTokenVerifier].
type GitHubVerifierOptions struct {
	// RequiredScopes are the scopes every token must grant, such as
	// user:email.
	RequiredScopes []string
	// Timeout bounds each request to GitHub's API, by default 10 seconds.
	Timeout time.Duration
	// CacheTTL, when set, keeps a successful verification this long, so
	// the verifier does not call GitHub's API on every request. Zero, the
	// default, calls it every time.
	CacheTTL time.Duration
	// MaxCacheSize caps the verifications kept. Zero means 10,000.
	MaxCacheSize int
	// APIURL is GitHub's API, by default https://api.github.com. Set it
	// for GitHub Enterprise Server, such as https://github.example.com/api/v3.
	APIURL string
	// HTTPClient calls GitHub's API in place of a client with Timeout
	// that follows no redirects.
	HTTPClient *http.Client
	// Logger receives why GitHub's API could not verify a token. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A GitHubTokenVerifier verifies GitHub OAuth tokens, which are opaque, by
// calling GitHub's API: /user for the user, and /user/repos for the
// X-OAuth-Scopes header. It is Python FastMCP's GitHubTokenVerifier.
//
// GitHub tokens name no audience, so it cannot tell which OAuth app a
// token was issued for, and any valid GitHub token passes, a personal
// access token included. Inside [NewGitHub] that is safe, since the proxy
// checks only tokens it got through its own OAuth app. On its own it
// authenticates some GitHub user, not a user of your app.
//
// When GitHub's API fails or rate-limits, VerifyToken returns an error
// that does not wrap [fastmcp.ErrInvalidToken], so the client keeps its
// token.
type GitHubTokenVerifier struct {
	fastmcp.BaseAuthProvider
	opts   GitHubVerifierOptions
	client *http.Client
	cache  *tokenCache
	logger *slog.Logger
}

// NewGitHubTokenVerifier returns a verifier for opts.
func NewGitHubTokenVerifier(opts GitHubVerifierOptions) *GitHubTokenVerifier {
	if opts.APIURL == "" {
		opts.APIURL = githubAPIURL
	}
	opts.APIURL = strings.TrimSuffix(opts.APIURL, "/")
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &GitHubTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: opts.RequiredScopes},
		opts:             opts,
		client:           apiClient(opts.HTTPClient, opts.Timeout),
		cache:            newTokenCache(opts.CacheTTL, opts.MaxCacheSize),
		logger:           logger,
	}
}

// githubHeaders are the headers of every request to GitHub's API.
var githubHeaders = map[string]string{
	"Accept":     "application/vnd.github.v3+json",
	"User-Agent": "FastMCP-GitHub-OAuth",
}

// VerifyToken verifies token with GitHub's API. The verified token's
// subject and client ID are the GitHub user's numeric ID, its scopes are
// the token's OAuth scopes, and its claims hold sub, login, name, email,
// avatar_url, and github_user_data, the whole /user response.
func (v *GitHubTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if cached, ok := v.cache.get(token); ok {
		return cached, nil
	}
	resp, err := getWithToken(ctx, v.client, v.opts.APIURL+"/user", token, githubHeaders)
	if err != nil {
		v.logger.Warn("GitHub token verification unavailable", "error", err)
		return nil, errUnavailable("GitHub", "a transport error")
	}
	switch {
	case resp.status != http.StatusOK && !githubTransient(resp):
		return nil, fmt.Errorf("%w: GitHub answered %d", fastmcp.ErrInvalidToken, resp.status)
	case resp.status != http.StatusOK:
		v.logger.Warn("GitHub token verification unavailable", "status", resp.status)
		return nil, errUnavailable("GitHub", "HTTP %d", resp.status)
	}
	var user map[string]any
	_ = json.Unmarshal(resp.body, &user)
	id, ok := user["id"]
	if !ok || id == nil {
		v.logger.Warn("GitHub token verification returned invalid user data")
		return nil, errUnavailable("GitHub", "an invalid user response")
	}
	userID := jsonString(id)
	scopes, unavailable, err := v.scopes(ctx, token)
	if err != nil {
		return nil, err
	}
	if !hasScopes(scopes, v.opts.RequiredScopes) {
		// Scopes that could not be read say nothing about the token, so
		// the verdict waits for GitHub.
		if unavailable != "" {
			return nil, errUnavailable("GitHub", "scopes (%s); required scopes could not be verified", unavailable)
		}
		return nil, fmt.Errorf("%w: the GitHub token lacks a required scope", fastmcp.ErrInvalidToken)
	}
	verified := &fastmcp.VerifiedToken{
		Token:    token,
		ClientID: userID,
		Scopes:   scopes,
		Subject:  userID,
		Claims: map[string]any{
			"sub":              userID,
			"login":            user["login"],
			"name":             user["name"],
			"email":            user["email"],
			"avatar_url":       user["avatar_url"],
			"github_user_data": user,
		},
	}
	// A verification made while the scopes could not be read has none,
	// and keeping it would keep it scopeless after GitHub recovers.
	if unavailable == "" {
		v.cache.put(token, verified)
	}
	return verified, nil
}

// scopes returns the token's OAuth scopes from the X-OAuth-Scopes header
// of /user/repos. When GitHub cannot answer with a server error or a
// transport error, it returns no scopes and why; a rate limit or another
// refusal is an error.
func (v *GitHubTokenVerifier) scopes(ctx context.Context, token string) (scopes []string, unavailable string, err error) {
	resp, err := getWithToken(ctx, v.client, v.opts.APIURL+"/user/repos", token, githubHeaders)
	switch {
	case err != nil:
		v.logger.Warn("GitHub scope verification unavailable", "error", err)
		return nil, "transport error", nil
	case resp.status >= 500:
		v.logger.Warn("GitHub scope verification unavailable", "status", resp.status)
		return nil, fmt.Sprintf("HTTP %d", resp.status), nil
	case githubTransient(resp):
		v.logger.Warn("GitHub scope verification unavailable", "status", resp.status)
		return nil, "", errUnavailable("GitHub", "scopes: HTTP %d", resp.status)
	case resp.status != http.StatusOK:
		return nil, "", fmt.Errorf("%w: GitHub answered %d for the token's scopes", fastmcp.ErrInvalidToken, resp.status)
	}
	header := resp.header.Get("X-OAuth-Scopes")
	// A GitHub App's user token has no X-OAuth-Scopes header, and a
	// successful /user call proves the user grant it acts with.
	if strings.TrimSpace(header) == "" {
		header = "user"
	}
	for s := range strings.SplitSeq(header, ",") {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes, "", nil
}

// githubTransient reports whether a GitHub API error is temporary rather
// than a verdict on the token: a server error or a rate limit, which
// GitHub reports as 429, or as 403 with no quota left, a Retry-After
// header, or a secondary rate limit message.
func githubTransient(resp *apiResponse) bool {
	switch {
	case resp.status >= 500, resp.status == http.StatusTooManyRequests:
		return true
	case resp.status != http.StatusForbidden:
		return false
	case resp.header.Get("X-RateLimit-Remaining") == "0", resp.header.Get("Retry-After") != "":
		return true
	}
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(resp.body, &body)
	return strings.Contains(strings.ToLower(body.Message), "secondary rate limit")
}

// jsonString returns a JSON value as Python's str would: a whole number
// without a fraction.
func jsonString(v any) string {
	if f, ok := v.(float64); ok && f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return fmt.Sprint(v)
}

// GitHubOptions configure [NewGitHub].
type GitHubOptions struct {
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the GitHub OAuth app's, and BaseURL is
	// required. The upstream endpoints default to GitHub's, and
	// TokenVerifier to a [GitHubTokenVerifier].
	Proxy oauth.ProxyOptions
	// RequiredScopes are the GitHub scopes every token must grant, by
	// default user.
	RequiredScopes []string
	// Verifier configures the default verifier. Its RequiredScopes are
	// RequiredScopes.
	Verifier GitHubVerifierOptions
}

// NewGitHub returns an [oauth.Proxy] in front of GitHub: Python
// FastMCP's GitHubProvider.
func NewGitHub(opts GitHubOptions) (*oauth.Proxy, error) {
	proxy := opts.Proxy
	if err := requireField("GitHub", "an UpstreamClientID", proxy.UpstreamClientID); err != nil {
		return nil, err
	}
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = githubAuthorizeURL
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = githubTokenURL
	}
	if proxy.TokenVerifier == nil {
		verifierOpts := opts.Verifier
		verifierOpts.RequiredScopes = opts.RequiredScopes
		if verifierOpts.RequiredScopes == nil {
			verifierOpts.RequiredScopes = []string{"user"}
		}
		if verifierOpts.Logger == nil {
			verifierOpts.Logger = proxy.Logger
		}
		proxy.TokenVerifier = NewGitHubTokenVerifier(verifierOpts)
	}
	return oauth.NewProxy(proxy)
}
