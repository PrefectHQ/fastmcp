package providers

import (
	"context"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// Auth0Options configure [NewAuth0].
type Auth0Options struct {
	// ConfigURL is the Auth0 tenant's discovery document, such as
	// https://your-tenant.us.auth0.com/.well-known/openid-configuration.
	// Required.
	ConfigURL string
	// Audience is the identifier of the Auth0 API the tokens are for.
	// Required.
	Audience string
	// RequiredScopes are the scopes every token must grant, by default
	// openid.
	RequiredScopes []string
	// Discovery configures the fetch of the discovery document.
	Discovery oauth.DiscoveryOptions
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the Auth0 application's, and BaseURL is
	// required.
	Proxy oauth.ProxyOptions
}

// NewAuth0 fetches the Auth0 tenant's discovery document and returns an
// [oauth.OIDCProxy] in front of it, for an Auth0 application with fixed
// credentials: Python FastMCP's Auth0Provider. For Auth0's Auth for MCP,
// where Auth0 registers the clients, use [NewAuth0MCP].
func NewAuth0(ctx context.Context, opts Auth0Options) (*oauth.OIDCProxy, error) {
	if err := requireField("Auth0", "an Audience", opts.Audience); err != nil {
		return nil, err
	}
	scopes := opts.RequiredScopes
	if scopes == nil {
		scopes = []string{"openid"}
	}
	oidc := oauth.OIDCProxyOptions{
		ConfigURL: opts.ConfigURL,
		Discovery: opts.Discovery,
		Audience:  opts.Audience,
		Proxy:     opts.Proxy,
	}
	if opts.Proxy.TokenVerifier == nil {
		oidc.RequiredScopes = scopes
	}
	return oauth.NewOIDCProxy(ctx, oidc)
}
