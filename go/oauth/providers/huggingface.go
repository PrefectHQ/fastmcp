package providers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// Hugging Face's endpoints, as Python FastMCP's HuggingFaceProvider names
// them.
const (
	huggingFaceAuthorizeURL = "https://huggingface.co/oauth/authorize"
	huggingFaceTokenURL     = "https://huggingface.co/oauth/token" //nolint:gosec // G101: an endpoint URL, not a credential
	huggingFaceUserinfoURL  = "https://huggingface.co/oauth/userinfo"
	huggingFaceWhoamiURL    = "https://huggingface.co/api/whoami-v2"
	huggingFaceUserAgent    = "FastMCP-HuggingFace-OAuth"
)

// huggingFaceDefaultScopes are the scopes a Hugging Face token has when
// neither userinfo nor whoami lists any, and the provider's default
// required scopes.
var huggingFaceDefaultScopes = []string{"openid", "profile"}

// HuggingFaceVerifierOptions configure a [HuggingFaceTokenVerifier].
type HuggingFaceVerifierOptions struct {
	// RequiredScopes are the scopes every token must grant.
	RequiredScopes []string
	// Timeout bounds each request to Hugging Face, by default 10 seconds.
	Timeout time.Duration
	// HTTPClient calls Hugging Face in place of a client with Timeout
	// that follows no redirects.
	HTTPClient *http.Client
	// Logger receives why Hugging Face could not verify a token. Nil
	// means slog.Default().
	Logger *slog.Logger
}

// A HuggingFaceTokenVerifier verifies Hugging Face OAuth access tokens,
// which are opaque, by calling https://huggingface.co/oauth/userinfo. When
// the userinfo response lists no scopes, or not the required ones, it
// also reads them from /api/whoami-v2, and a token with no scopes from
// either has openid and profile. It is Python FastMCP's
// HuggingFaceTokenVerifier.
//
// The userinfo endpoint does not say which OAuth app a token was issued
// for, so any valid Hugging Face token passes, one issued to another app
// included. Inside [NewHuggingFace] that is safe, since the proxy checks
// only tokens it got through its own app. On its own it authenticates
// some Hugging Face user, not a user of your app.
//
// When Hugging Face cannot answer, with a transport error, a server
// error, a rate limit, or a body that is not JSON, VerifyToken returns an
// error that does not wrap [fastmcp.ErrInvalidToken], so the client keeps
// its token; Python refuses the token then.
type HuggingFaceTokenVerifier struct {
	fastmcp.BaseAuthProvider
	client *http.Client
	logger *slog.Logger
}

// NewHuggingFaceTokenVerifier returns a verifier for opts.
func NewHuggingFaceTokenVerifier(opts HuggingFaceVerifierOptions) *HuggingFaceTokenVerifier {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &HuggingFaceTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: opts.RequiredScopes},
		client:           apiClient(opts.HTTPClient, opts.Timeout),
		logger:           logger,
	}
}

// VerifyToken verifies token with Hugging Face. The verified token's
// subject and client ID are the user's sub, and its claims hold sub,
// name, preferred_username, email, email_verified, profile, picture,
// organizations, huggingface_userinfo, the whole userinfo response, and
// huggingface_whoami, the whoami response or nil.
func (v *HuggingFaceTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	user, err := opaqueAPIGet(ctx, v.client, v.logger, "Hugging Face", huggingFaceUserinfoURL, token, huggingFaceUserAgent)
	if err != nil {
		return nil, err
	}
	sub := firstTruthy(user["sub"])
	if sub == nil {
		return nil, fmt.Errorf("%w: the Hugging Face userinfo names no subject", fastmcp.ErrInvalidToken)
	}
	scopes := huggingFaceScopes(user)
	var whoami map[string]any
	if len(scopes) == 0 || !hasScopes(scopes, v.Scopes) {
		if whoami, err = v.whoami(ctx, token); err != nil {
			return nil, err
		}
		for _, s := range huggingFaceScopes(whoami) {
			if !slices.Contains(scopes, s) {
				scopes = append(scopes, s)
			}
		}
	}
	if len(scopes) == 0 {
		scopes = slices.Clone(huggingFaceDefaultScopes)
	}
	if !hasScopes(scopes, v.Scopes) {
		return nil, fmt.Errorf("%w: the Hugging Face token lacks a required scope", fastmcp.ErrInvalidToken)
	}
	subject := jsonString(sub)
	var whoamiClaim any
	if whoami != nil {
		whoamiClaim = whoami
	}
	return &fastmcp.VerifiedToken{
		Token:    token,
		ClientID: subject,
		Scopes:   scopes,
		Subject:  subject,
		Claims: map[string]any{
			"sub":                  subject,
			"name":                 user["name"],
			"preferred_username":   firstTruthy(user["preferred_username"], user["nickname"], user["name"]),
			"email":                user["email"],
			"email_verified":       user["email_verified"],
			"profile":              user["profile"],
			"picture":              user["picture"],
			"organizations":        user["organizations"],
			"huggingface_userinfo": user,
			"huggingface_whoami":   whoamiClaim,
		},
	}, nil
}

// whoami returns the whoami response, nil when Hugging Face refuses it, or
// errUnavailable when it cannot answer.
func (v *HuggingFaceTokenVerifier) whoami(ctx context.Context, token string) (map[string]any, error) {
	whoami, err := opaqueAPIGet(ctx, v.client, v.logger, "Hugging Face", huggingFaceWhoamiURL, token, huggingFaceUserAgent)
	if errors.Is(err, fastmcp.ErrInvalidToken) {
		return nil, nil
	}
	return whoami, err
}

// huggingFaceScopes returns the scopes a userinfo or whoami response
// lists: its scope or scopes member, or else auth.accessToken.scopes or
// .scope, whose items may be objects with a name.
func huggingFaceScopes(data map[string]any) []string {
	if value := firstTruthy(data["scope"], data["scopes"]); value != nil {
		return parseScopeValue(value)
	}
	authInfo, _ := data["auth"].(map[string]any)
	accessToken, _ := authInfo["accessToken"].(map[string]any)
	nested := firstTruthy(accessToken["scopes"], accessToken["scope"])
	if items, ok := nested.([]any); ok {
		names := make([]any, len(items))
		for i, item := range items {
			names[i] = item
			if object, ok := item.(map[string]any); ok {
				names[i] = object["name"]
			}
		}
		nested = names
	}
	return parseScopeValue(nested)
}

// HuggingFaceOptions configure [NewHuggingFace].
type HuggingFaceOptions struct {
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the Hugging Face OAuth app's, and BaseURL
	// is required. The secret may be empty for a public PKCE app, and then
	// JWTSigningKey or JWTSigningKeyBytes is required. The upstream
	// endpoints default to Hugging Face's, and TokenVerifier to a
	// [HuggingFaceTokenVerifier]. Set ExtraAuthorizeParams to
	// {"orgIds": "your-org-id"} for organization grants.
	Proxy oauth.ProxyOptions
	// RequiredScopes are the scopes every token must grant, checked
	// against the scopes in Hugging Face's token response, by default
	// openid and profile.
	RequiredScopes []string
	// Verifier configures the default verifier, which has no required
	// scopes.
	Verifier HuggingFaceVerifierOptions
}

// NewHuggingFace returns an [oauth.Proxy] in front of Hugging Face:
// Python FastMCP's HuggingFaceProvider.
//
// The proxy verifies each upstream access token at the userinfo endpoint,
// and takes its scopes from the token response Hugging Face sent with it.
func NewHuggingFace(opts HuggingFaceOptions) (*oauth.Proxy, error) {
	proxy := opts.Proxy
	if err := requireField("Hugging Face", "an UpstreamClientID", proxy.UpstreamClientID); err != nil {
		return nil, err
	}
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = huggingFaceAuthorizeURL
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = huggingFaceTokenURL
	}
	if proxy.TokenVerifier == nil {
		verifierOpts := opts.Verifier
		verifierOpts.RequiredScopes = nil
		if verifierOpts.Logger == nil {
			verifierOpts.Logger = proxy.Logger
		}
		proxy.TokenVerifier = NewHuggingFaceTokenVerifier(verifierOpts)
	}
	proxy.RequiredScopes = opts.RequiredScopes
	if proxy.RequiredScopes == nil {
		proxy.RequiredScopes = slices.Clone(huggingFaceDefaultScopes)
	}
	// Hugging Face's access tokens are opaque, so the proxy takes their
	// scopes, and checks the required ones, from the token response.
	proxy.Hooks.AlternateVerification = true
	return oauth.NewProxy(proxy)
}
