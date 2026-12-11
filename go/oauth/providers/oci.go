package providers

import (
	"context"
	"net/url"
	"strings"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// ociDomainSuffix ends the host of every Oracle-hosted OCI IAM identity
// domain, such as idcs-0123456789abcdef.identity.oraclecloud.com.
const ociDomainSuffix = ".identity.oraclecloud.com"

// OCIOptions configure [NewOCI].
type OCIOptions struct {
	// ConfigURL is the OCI IAM identity domain's discovery document, such
	// as https://idcs-0123456789abcdef.identity.oraclecloud.com/.well-known/openid-configuration.
	// Required.
	ConfigURL string
	// Audience, when set, is the audience the identity domain's access
	// tokens name, which the default verifier checks and the proxy sends
	// to the domain.
	Audience string
	// RequiredScopes are the scopes every token must grant, by default
	// openid.
	RequiredScopes []string
	// Discovery configures the fetch of the discovery document. Every
	// Oracle-hosted identity domain names the issuer
	// https://identity.oraclecloud.com/, which is not the URL its document
	// is served from, so for a ConfigURL on a host under
	// identity.oraclecloud.com, NewOCI sets SkipIssuerCheck. For a domain
	// served from a custom host, set it here.
	Discovery oauth.DiscoveryOptions
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the identity domain's integrated
	// application's, and BaseURL is required.
	Proxy oauth.ProxyOptions
}

// NewOCI fetches an OCI IAM identity domain's discovery document and
// returns an [oauth.OIDCProxy] in front of it: Python FastMCP's
// OCIProvider. The identity domain's access tokens do not call OCI's
// control plane themselves; exchange them for a user principal session
// token first, in the tool that needs one. As in Python, the proxy sends
// no scope with the upstream code exchange.
func NewOCI(ctx context.Context, opts OCIOptions) (*oauth.OIDCProxy, error) {
	discovery := opts.Discovery
	if u, err := url.Parse(opts.ConfigURL); err == nil && u.Scheme == "https" && strings.HasSuffix(strings.ToLower(u.Hostname()), ociDomainSuffix) {
		// Oracle names one issuer for every domain; the document still
		// comes from the operator's domain, and its JWKS signs only that
		// domain's tokens.
		discovery.SkipIssuerCheck = true
	}
	oidc := oauth.OIDCProxyOptions{
		ConfigURL: opts.ConfigURL,
		Discovery: discovery,
		Audience:  opts.Audience,
		Proxy:     opts.Proxy,
	}
	if opts.Proxy.TokenVerifier == nil {
		oidc.RequiredScopes = opts.RequiredScopes
		if oidc.RequiredScopes == nil {
			oidc.RequiredScopes = []string{"openid"}
		}
	}
	return oauth.NewOIDCProxy(ctx, oidc)
}
