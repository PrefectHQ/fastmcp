package providers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// ClerkVerifierOptions configure a [ClerkTokenVerifier].
type ClerkVerifierOptions struct {
	// Domain is the Clerk instance domain, such as
	// saving-primate-16.clerk.accounts.dev. A scheme and trailing slashes
	// are dropped, since the Clerk dashboard shows the domain as a URL.
	// Required.
	Domain string
	// ClientID, when set, is the audience every token must name, and
	// with ClientSecret, authenticates the verifier to the introspection
	// endpoint.
	ClientID     string
	ClientSecret string
	// RequiredScopes are the scopes introspection must report.
	RequiredScopes []string
	// Timeout bounds each request to Clerk, by default 10 seconds.
	Timeout time.Duration
	// HTTPClient calls Clerk in place of a client with Timeout that
	// follows no redirects.
	HTTPClient *http.Client
	// Logger receives why Clerk could not verify a token. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A ClerkTokenVerifier verifies Clerk OAuth access tokens with the
// instance's RFC 7662 introspection endpoint, /oauth/token_info, which
// must report the token active, its audience the ClientID, and the
// required scopes, and then reads the user's profile from
// /oauth/userinfo, whose failure it ignores. It is Python FastMCP's
// ClerkTokenVerifier.
//
// Active counts only when it is the JSON boolean true, as in
// [auth.IntrospectionTokenVerifier]. When Clerk cannot answer, with a
// transport error, a server error, a rate limit, or a body that is not
// JSON, VerifyToken returns an error that does not wrap
// [fastmcp.ErrInvalidToken], so the client keeps its token; Python refuses
// the token then.
type ClerkTokenVerifier struct {
	fastmcp.BaseAuthProvider
	opts             ClerkVerifierOptions
	introspectionURL string
	userinfoURL      string
	client           *http.Client
	logger           *slog.Logger
}

// clerkDomain drops a scheme and trailing slashes from a Clerk domain.
func clerkDomain(domain string) string {
	domain = strings.TrimPrefix(domain, "https://")
	domain = strings.TrimPrefix(domain, "http://")
	return strings.TrimRight(domain, "/")
}

// NewClerkTokenVerifier returns a verifier for opts, or an error when
// Domain is missing.
func NewClerkTokenVerifier(opts ClerkVerifierOptions) (*ClerkTokenVerifier, error) {
	domain := clerkDomain(opts.Domain)
	if err := requireField("Clerk", "a Domain", domain); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &ClerkTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: opts.RequiredScopes},
		opts:             opts,
		introspectionURL: "https://" + domain + "/oauth/token_info",
		userinfoURL:      "https://" + domain + "/oauth/userinfo",
		client:           apiClient(opts.HTTPClient, opts.Timeout),
		logger:           logger,
	}, nil
}

// VerifyToken verifies token with Clerk. The verified token's subject is
// the sub that introspection, or else userinfo, reports; its client ID the
// audience, or else the subject; its scopes and expiry introspection's;
// and its claims sub, aud, iss, the profile members of the userinfo
// response, and clerk_user_data, the whole userinfo response or nil.
func (v *ClerkTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	info, err := v.introspect(ctx, token)
	if err != nil {
		return nil, err
	}
	if active, _ := info["active"].(bool); !active {
		return nil, fmt.Errorf("%w: Clerk reports the token inactive", fastmcp.ErrInvalidToken)
	}
	var scopes []string
	switch scope := info["scope"].(type) {
	case nil:
	case string:
		scopes = strings.Fields(scope)
	default:
		return nil, fmt.Errorf("%w: Clerk reports a scope that is not a string", fastmcp.ErrInvalidToken)
	}
	aud := firstTruthy(info["aud"], info["client_id"])
	audience, isString := aud.(string)
	if aud != nil && !isString || v.opts.ClientID != "" && audience != v.opts.ClientID {
		return nil, fmt.Errorf("%w: the Clerk token is not for this client", fastmcp.ErrInvalidToken)
	}
	// Without scopes from introspection the required ones cannot be
	// checked, so the token is refused rather than assumed to have them.
	if len(v.Scopes) > 0 && (len(scopes) == 0 || !hasScopes(scopes, v.Scopes)) {
		return nil, fmt.Errorf("%w: the Clerk token lacks a required scope", fastmcp.ErrInvalidToken)
	}
	user := v.userinfo(ctx, token)
	sub := firstTruthy(info["sub"], user["sub"])
	if sub == nil {
		return nil, fmt.Errorf("%w: the Clerk token names no subject", fastmcp.ErrInvalidToken)
	}
	subject := jsonString(sub)
	clientID := audience
	if clientID == "" {
		clientID = subject
	}
	var userData any
	if len(user) > 0 {
		userData = user
	}
	return &fastmcp.VerifiedToken{
		Token:     token,
		ClientID:  clientID,
		Scopes:    scopes,
		ExpiresAt: clerkExpiry(info["exp"]),
		Subject:   subject,
		Claims: map[string]any{
			"sub":                subject,
			"aud":                aud,
			"email":              user["email"],
			"email_verified":     user["email_verified"],
			"name":               user["name"],
			"picture":            user["picture"],
			"given_name":         user["given_name"],
			"family_name":        user["family_name"],
			"preferred_username": user["preferred_username"],
			"iss":                user["iss"],
			"clerk_user_data":    userData,
		},
	}, nil
}

// introspect asks the introspection endpoint about token, authenticating
// with HTTP Basic when the verifier has a client secret, and naming the
// client in the form when it has only a client ID.
func (v *ClerkTokenVerifier) introspect(ctx context.Context, token string) (map[string]any, error) {
	form := url.Values{"token": {token}}
	if v.opts.ClientID != "" && v.opts.ClientSecret == "" {
		form.Set("client_id", v.opts.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.introspectionURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "FastMCP-Clerk-OAuth")
	if v.opts.ClientID != "" && v.opts.ClientSecret != "" {
		req.SetBasicAuth(v.opts.ClientID, v.opts.ClientSecret)
	}
	resp, err := send(v.client, req)
	if err != nil {
		v.logger.Warn("Clerk token verification unavailable", "error", err)
		return nil, errUnavailable("Clerk", "a transport error")
	}
	return opaqueAPIObject(v.logger, "Clerk", resp)
}

// userinfo returns the user's profile, or nil when Clerk does not give
// one, which does not change the verdict on the token.
func (v *ClerkTokenVerifier) userinfo(ctx context.Context, token string) map[string]any {
	resp, err := getWithToken(ctx, v.client, v.userinfoURL, token, map[string]string{"User-Agent": "FastMCP-Clerk-OAuth"})
	if err != nil || resp.status != http.StatusOK {
		return nil
	}
	user, err := opaqueAPIObject(v.logger, "Clerk", resp)
	if err != nil {
		return nil
	}
	return user
}

// clerkExpiry reads an introspection exp as Python's int() does: a number
// in seconds, truncated, or a string of digits. Anything else is no
// expiry.
func clerkExpiry(exp any) time.Time {
	switch v := exp.(type) {
	case float64:
		return time.Unix(int64(v), 0)
	case string:
		if secs, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return time.Unix(secs, 0)
		}
	}
	return time.Time{}
}

// ClerkOptions configure [NewClerk].
type ClerkOptions struct {
	// Domain is the Clerk instance domain, such as
	// saving-primate-16.clerk.accounts.dev. A scheme and trailing slashes
	// are dropped. Required.
	Domain string
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the Clerk OAuth application's, and BaseURL
	// is required. The secret may be empty for a public PKCE application,
	// and then JWTSigningKey or JWTSigningKeyBytes is required. The
	// upstream endpoints default to the instance's, and TokenVerifier to a
	// [ClerkTokenVerifier].
	Proxy oauth.ProxyOptions
	// RequiredScopes are the Clerk scopes every token must grant, by
	// default openid, email, and profile.
	RequiredScopes []string
	// Verifier configures the default verifier. Its Domain, ClientID,
	// ClientSecret, and RequiredScopes come from the options above.
	Verifier ClerkVerifierOptions
}

// NewClerk returns an [oauth.Proxy] in front of a Clerk instance: Python
// FastMCP's ClerkProvider.
func NewClerk(opts ClerkOptions) (*oauth.Proxy, error) {
	domain := clerkDomain(opts.Domain)
	if err := requireField("Clerk", "a Domain", domain); err != nil {
		return nil, err
	}
	proxy := opts.Proxy
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = "https://" + domain + "/oauth/authorize"
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = "https://" + domain + "/oauth/token"
	}
	if proxy.TokenVerifier == nil {
		verifierOpts := opts.Verifier
		verifierOpts.Domain = domain
		verifierOpts.ClientID = proxy.UpstreamClientID
		verifierOpts.ClientSecret = proxy.UpstreamClientSecret
		verifierOpts.RequiredScopes = opts.RequiredScopes
		if verifierOpts.RequiredScopes == nil {
			verifierOpts.RequiredScopes = []string{"openid", "email", "profile"}
		}
		if verifierOpts.Logger == nil {
			verifierOpts.Logger = proxy.Logger
		}
		// The domain is not empty, which is all the verifier checks.
		proxy.TokenVerifier, _ = NewClerkTokenVerifier(verifierOpts)
	}
	return oauth.NewProxy(proxy)
}
