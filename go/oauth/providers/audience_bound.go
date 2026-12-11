package providers

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// An AudienceBoundProvider is an [auth.RemoteAuthProvider] for an
// authorization server that names the RFC 8707 resource a client asked
// for in each token's aud claim, such as WorkOS AuthKit, Auth0's Auth for
// MCP, and Authplane. When the provider built its own verifier, Routes
// binds that verifier to the resource URL it advertises in protected
// resource metadata, so a token minted for another server is refused, as
// Python FastMCP's set_mcp_path does.
//
// Until Routes names the real path, the default verifier is bound to the
// resource URL of an MCP endpoint at /mcp, the server's default path, so
// a provider whose routes were never built refuses tokens for other
// servers rather than accepting them. Python accepts any audience until
// its path is set.
type AudienceBoundProvider struct {
	*auth.RemoteAuthProvider
	// bound is the default verifier, or nil when the caller gave a
	// verifier or an audience of their own, which are never rewritten.
	bound     *remoteAudienceVerifier
	announced atomic.Bool
	name      string
	logger    *slog.Logger
}

// defaultMCPPath is the path the server serves its MCP endpoint at unless
// told otherwise.
const defaultMCPPath = "/mcp"

// newAudienceBoundProvider returns the provider for opts. bound, when not
// nil, is opts.TokenVerifier.
func newAudienceBoundProvider(opts auth.RemoteAuthOptions, bound *remoteAudienceVerifier, name string, logger *slog.Logger) (*AudienceBoundProvider, error) {
	p, err := auth.NewRemoteAuthProvider(opts)
	if err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	if bound != nil {
		// NewRemoteAuthProvider checked that the base URL makes a
		// resource URL for /mcp.
		resource := p.ResourceURL(defaultMCPPath)
		bound.audience.Store(&resource)
	}
	return &AudienceBoundProvider{RemoteAuthProvider: p, bound: bound, name: name, logger: logger}, nil
}

// Routes binds the default verifier's audience to the resource URL of the
// MCP endpoint at mcpPath, and returns the provider's routes.
func (p *AudienceBoundProvider) Routes(mcpPath string) []fastmcp.AuthRoute {
	if resource := p.ResourceURL(mcpPath); p.bound != nil && resource != "" {
		// The binding is logged the first time routes are built, and
		// again whenever it changes.
		if previous := p.bound.audience.Swap(&resource); *previous != resource || !p.announced.Swap(true) {
			p.logger.Info(p.name+" tokens will be validated against the resource URL as their audience; configure the authorization server to issue tokens for it", "aud", resource)
		}
	}
	return p.RemoteAuthProvider.Routes(mcpPath)
}

// remoteAudienceVerifier verifies tokens with the verifier it wraps, and
// refuses a token whose aud does not name the audience it is bound to.
type remoteAudienceVerifier struct {
	fastmcp.AuthProvider
	audience atomic.Pointer[string]
}

// VerifyToken verifies token and checks its audience.
func (v *remoteAudienceVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.AuthProvider.VerifyToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if audience := v.audience.Load(); !remoteAudienceNames(verified.Claims["aud"], *audience) {
		return nil, fmt.Errorf("%w: the audience %v is not %s", fastmcp.ErrInvalidToken, verified.Claims["aud"], *audience)
	}
	return verified, nil
}

// remoteAudienceNames reports whether aud, a string or a list, names
// audience, as JWTVerifier compares an audience.
func remoteAudienceNames(aud any, audience string) bool {
	if list, ok := aud.([]any); ok {
		return slices.Contains(list, any(audience))
	}
	s, ok := aud.(string)
	return ok && s == audience
}
