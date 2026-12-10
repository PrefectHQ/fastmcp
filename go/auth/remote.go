package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// RemoteAuthOptions configure a [RemoteAuthProvider].
type RemoteAuthOptions struct {
	// TokenVerifier verifies the tokens, such as a [JWTVerifier].
	TokenVerifier fastmcp.AuthProvider
	// AuthorizationServers are the issuers of the tokens, which protected
	// resource metadata advertises. It needs at least one.
	AuthorizationServers []string
	// BaseURL is the server's public URL, such as https://api.example.com.
	BaseURL string
	// ResourceBaseURL, when set, is the base of the advertised resource URL
	// in place of BaseURL. It does not set the verifier's audience.
	ResourceBaseURL string
	// ScopesSupported are the scopes to advertise. Nil advertises the
	// verifier's. Set it when clients request scopes in another form than
	// tokens carry them, such as Microsoft Entra ID's full URIs.
	ScopesSupported []string
	// ChallengeScopes are the scopes a challenge asks for in place of the
	// required scopes. Nil asks the verifier to translate them.
	ChallengeScopes []string
	// RequiredScopes are the scopes every request needs. Nil uses the
	// verifier's.
	RequiredScopes []string
	// ResourceName is a name for the resource that people read.
	ResourceName string
	// ResourceDocumentation is the URL of the resource's documentation.
	ResourceDocumentation string
	// AuthorizationServerMetadataURLs, when set, makes the provider also
	// serve /.well-known/oauth-authorization-server with the RFC 8414
	// metadata of the first of these URLs that answers, for clients that
	// look for it on the resource server, as Python FastMCP's Auth0 and
	// Descope providers do. The document is cached for five minutes, and
	// after a failed fetch no request fetches again for five seconds.
	AuthorizationServerMetadataURLs []string
	// AuthorizationServerName names the authorization server in the error
	// a client gets when no metadata URL answers, which says only that the
	// fetch failed. The default is "authorization server".
	AuthorizationServerName string
	// HTTPClient fetches the authorization server metadata in place of a
	// client with a 5-second timeout that follows no redirects.
	HTTPClient *http.Client
	// Logger receives why a metadata URL did not answer, which the client
	// does not get. Nil means slog.Default().
	Logger *slog.Logger
}

// A RemoteAuthProvider protects a server with tokens that known
// authorization servers issue: it verifies them with a verifier, and
// serves the RFC 9728 protected resource metadata that tells a client
// where to get one. It is Python FastMCP's RemoteAuthProvider.
type RemoteAuthProvider struct {
	fastmcp.BaseAuthProvider
	opts RemoteAuthOptions
	// forwarder serves the authorization server metadata, or is nil.
	forwarder *metadataForwarder
}

// NewRemoteAuthProvider returns a provider for opts, or an error when it
// has no verifier, no authorization server, or no base URL.
func NewRemoteAuthProvider(opts RemoteAuthOptions) (*RemoteAuthProvider, error) {
	switch {
	case opts.TokenVerifier == nil:
		return nil, errors.New("auth: a RemoteAuthProvider needs a TokenVerifier")
	case len(opts.AuthorizationServers) == 0:
		return nil, errors.New("auth: a RemoteAuthProvider needs at least one authorization server")
	case opts.BaseURL == "":
		return nil, errors.New("auth: a RemoteAuthProvider needs a BaseURL")
	}
	required := opts.RequiredScopes
	if required == nil {
		required = opts.TokenVerifier.RequiredScopes()
	}
	p := &RemoteAuthProvider{
		BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: opts.BaseURL, ResourceBaseURL: opts.ResourceBaseURL, Scopes: required},
		opts:             opts,
	}
	if len(opts.AuthorizationServerMetadataURLs) > 0 {
		p.forwarder = newMetadataForwarder(opts)
	}
	// Check the metadata now rather than when the server starts.
	if _, err := p.metadataRoute("/mcp"); err != nil {
		return nil, err
	}
	return p, nil
}

// VerifyToken verifies token with the verifier.
func (p *RemoteAuthProvider) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	return p.opts.TokenVerifier.VerifyToken(ctx, token)
}

// ScopesSupported returns the ScopesSupported option, or the verifier's.
func (p *RemoteAuthProvider) ScopesSupported() []string {
	if p.opts.ScopesSupported != nil {
		return p.opts.ScopesSupported
	}
	return p.opts.TokenVerifier.ScopesSupported()
}

// ChallengeScopes returns the ChallengeScopes option for a challenge that
// needs the required scopes, and otherwise what the verifier translates
// required to.
func (p *RemoteAuthProvider) ChallengeScopes(required []string) []string {
	effective := required
	if effective == nil {
		effective = p.Scopes
	}
	if p.opts.ChallengeScopes != nil && slices.Equal(effective, p.Scopes) {
		return p.opts.ChallengeScopes
	}
	return p.opts.TokenVerifier.ChallengeScopes(required)
}

// Routes returns the protected resource metadata route for the endpoint
// at mcpPath, and with AuthorizationServerMetadataURLs, the route that
// forwards the authorization server metadata.
func (p *RemoteAuthProvider) Routes(mcpPath string) []fastmcp.AuthRoute {
	route, err := p.metadataRoute(mcpPath)
	if err != nil {
		// NewRemoteAuthProvider checked the options, so only an mcpPath
		// that makes the resource URL invalid gets here.
		return nil
	}
	routes := []fastmcp.AuthRoute{route}
	if p.forwarder != nil {
		routes = append(routes, fastmcp.AuthRoute{Path: authorizationServerMetadataPath, Handler: p.forwarder})
	}
	return routes
}

func (p *RemoteAuthProvider) metadataRoute(mcpPath string) (fastmcp.AuthRoute, error) {
	resource := p.ResourceURL(mcpPath)
	if resource == "" {
		return fastmcp.AuthRoute{}, errors.New("auth: the BaseURL is not an http or https URL")
	}
	scopes := p.ScopesSupported()
	if scopes == nil {
		scopes = []string{}
	}
	return NewProtectedResourceRoute(ProtectedResourceMetadata{
		Resource:              resource,
		AuthorizationServers:  p.opts.AuthorizationServers,
		ScopesSupported:       scopes,
		ResourceName:          p.opts.ResourceName,
		ResourceDocumentation: p.opts.ResourceDocumentation,
	})
}
