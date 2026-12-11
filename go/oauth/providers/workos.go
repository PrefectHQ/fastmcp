package providers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// WorkOSVerifierOptions configure a [WorkOSTokenVerifier].
type WorkOSVerifierOptions struct {
	// AuthKitDomain is the WorkOS AuthKit domain, such as
	// https://your-app.authkit.app. Required.
	AuthKitDomain string
	// RequiredScopes are the scopes the userinfo response must list.
	RequiredScopes []string
	// Timeout bounds each request to WorkOS, by default 10 seconds.
	Timeout time.Duration
	// HTTPClient calls WorkOS in place of a client with Timeout that
	// follows no redirects.
	HTTPClient *http.Client
	// Logger receives why WorkOS could not verify a token. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A WorkOSTokenVerifier verifies WorkOS AuthKit access tokens, which are
// opaque, by calling the AuthKit domain's /oauth2/userinfo endpoint. It is
// Python FastMCP's WorkOSTokenVerifier.
//
// The userinfo endpoint does not say which OAuth app a token was issued
// for, so any valid token for a user of the AuthKit domain passes, one
// issued to another app on the domain included. Inside [NewWorkOS] that
// is safe, since the proxy checks only tokens it got through its own
// client. On its own it authenticates some user of the domain, not a user
// of your app.
//
// When WorkOS cannot answer, with a transport error, a server error, a
// rate limit, or a body that is not JSON, VerifyToken returns an error
// that does not wrap [fastmcp.ErrInvalidToken], so the client keeps its
// token; Python refuses the token then.
type WorkOSTokenVerifier struct {
	fastmcp.BaseAuthProvider
	userinfoURL string
	client      *http.Client
	logger      *slog.Logger
}

// NewWorkOSTokenVerifier returns a verifier for opts, or an error when
// AuthKitDomain is missing.
func NewWorkOSTokenVerifier(opts WorkOSVerifierOptions) (*WorkOSTokenVerifier, error) {
	if err := requireField("WorkOS", "an AuthKitDomain", opts.AuthKitDomain); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &WorkOSTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: opts.RequiredScopes},
		userinfoURL:      strings.TrimRight(opts.AuthKitDomain, "/") + "/oauth2/userinfo",
		client:           apiClient(opts.HTTPClient, opts.Timeout),
		logger:           logger,
	}, nil
}

// VerifyToken verifies token with the userinfo endpoint. The verified
// token's subject is the user's sub, its client ID the sub or "unknown",
// its scopes the userinfo response's scope or scopes member, and its
// claims sub, email, email_verified, name, given_name, and family_name.
func (v *WorkOSTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	user, err := opaqueAPIGet(ctx, v.client, v.logger, "WorkOS", v.userinfoURL, token, "FastMCP-WorkOS-OAuth")
	if err != nil {
		return nil, err
	}
	scopes := parseScopeValue(firstTruthy(user["scope"], user["scopes"]))
	if !hasScopes(scopes, v.Scopes) {
		return nil, fmt.Errorf("%w: the WorkOS token lacks a required scope", fastmcp.ErrInvalidToken)
	}
	subject, _ := user["sub"].(string)
	clientID := "unknown"
	if sub, ok := user["sub"]; ok && sub != nil {
		clientID = jsonString(sub)
	}
	return &fastmcp.VerifiedToken{
		Token:    token,
		ClientID: clientID,
		Scopes:   scopes,
		Subject:  subject,
		Claims: map[string]any{
			"sub":            user["sub"],
			"email":          user["email"],
			"email_verified": user["email_verified"],
			"name":           user["name"],
			"given_name":     user["given_name"],
			"family_name":    user["family_name"],
		},
	}, nil
}

// WorkOSOptions configure [NewWorkOS].
type WorkOSOptions struct {
	// AuthKitDomain is the WorkOS AuthKit domain, such as
	// https://your-app.authkit.app; https:// is added when it has no
	// scheme. Required.
	AuthKitDomain string
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the WorkOS Connect application's, and
	// BaseURL is required. The upstream endpoints default to the AuthKit
	// domain's, and TokenVerifier to a [WorkOSTokenVerifier]. Set
	// ExtraAuthorizeParams to {"scope": "openid profile email
	// offline_access"} for WorkOS to issue refresh tokens.
	Proxy oauth.ProxyOptions
	// RequiredScopes are the scopes every token must grant, checked
	// against the scopes in WorkOS's token response, since its userinfo
	// response lists none. The default is none.
	RequiredScopes []string
	// Verifier configures the default verifier. Its AuthKitDomain is
	// AuthKitDomain, and it has no required scopes.
	Verifier WorkOSVerifierOptions
}

// NewWorkOS returns an [oauth.Proxy] in front of a WorkOS Connect
// application: Python FastMCP's WorkOSProvider. For WorkOS AuthKit with
// dynamic client registration, use [NewAuthKit].
//
// The proxy verifies each upstream access token at the userinfo endpoint,
// and takes its scopes from the token response WorkOS sent with it.
func NewWorkOS(opts WorkOSOptions) (*oauth.Proxy, error) {
	if err := requireField("WorkOS", "an AuthKitDomain", opts.AuthKitDomain); err != nil {
		return nil, err
	}
	domain := opts.AuthKitDomain
	if !strings.HasPrefix(domain, "http://") && !strings.HasPrefix(domain, "https://") {
		domain = "https://" + domain
	}
	domain = strings.TrimRight(domain, "/")
	proxy := opts.Proxy
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = domain + "/oauth2/authorize"
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = domain + "/oauth2/token"
	}
	if proxy.TokenVerifier == nil {
		verifierOpts := opts.Verifier
		verifierOpts.AuthKitDomain = domain
		verifierOpts.RequiredScopes = nil
		if verifierOpts.Logger == nil {
			verifierOpts.Logger = proxy.Logger
		}
		// The domain is not empty, which is all the verifier checks.
		proxy.TokenVerifier, _ = NewWorkOSTokenVerifier(verifierOpts)
	}
	proxy.RequiredScopes = opts.RequiredScopes
	if proxy.RequiredScopes == nil {
		proxy.RequiredScopes = []string{}
	}
	// WorkOS's userinfo response carries no scopes, so the proxy takes
	// them, and checks the required ones, from the token response.
	proxy.Hooks.AlternateVerification = true
	return oauth.NewProxy(proxy)
}
