package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A Source is a verifier that a [MultiAuth] tries, with the ID that names
// it in the client IDs it verifies.
type Source struct {
	// ID names the source. Empty derives it from the verifier's
	// configuration, as [SourceID] does.
	ID string
	// Verifier verifies the source's tokens.
	Verifier fastmcp.AuthProvider
}

// MultiAuthOptions configure a [MultiAuth]. Give a Server, at least one
// verifier, or both.
type MultiAuthOptions struct {
	// Server, when set, is tried first, and serves the routes and the
	// OAuth metadata.
	Server fastmcp.AuthProvider
	// ServerSourceID names the server. Empty derives it from the server's
	// configuration.
	ServerSourceID string
	// Verifiers are tried after the server, in order.
	Verifiers []Source
	// BaseURL and ResourceBaseURL build the resource URL in the challenge.
	// Set them on the server instead when it serves metadata, so the two
	// agree.
	BaseURL         string
	ResourceBaseURL string
	// RequiredScopes are the scopes every request needs. Nil uses the
	// server's, or none without a server; each verifier still checks its
	// own.
	RequiredScopes []string
}

// MultiAuth accepts tokens from several sources: an optional server, such
// as an OAuth proxy for people, and verifiers, such as a JWTVerifier for
// machine clients. It is Python FastMCP's MultiAuth. The first source that
// verifies a token wins, and the client ID it reports is qualified with
// the source, so two sources cannot present the same principal.
type MultiAuth struct {
	fastmcp.BaseAuthProvider
	server    fastmcp.AuthProvider
	verifiers []fastmcp.AuthProvider
	sources   []Source
	override  []string
}

// NewMultiAuth returns a MultiAuth for opts, or an error when it has no
// source, a ServerSourceID without a server, or source IDs that are blank,
// padded with whitespace, or repeated.
func NewMultiAuth(opts MultiAuthOptions) (*MultiAuth, error) {
	switch {
	case opts.ServerSourceID != "" && opts.Server == nil:
		return nil, errors.New("auth: ServerSourceID requires a Server")
	case opts.Server == nil && len(opts.Verifiers) == 0:
		return nil, errors.New("auth: MultiAuth requires at least a Server or one verifier")
	}
	m := &MultiAuth{server: opts.Server, override: opts.RequiredScopes}
	base := fastmcp.BaseAuthProvider{BaseURL: opts.BaseURL, ResourceBaseURL: opts.ResourceBaseURL, Scopes: opts.RequiredScopes}
	if opts.Server != nil {
		id := opts.ServerSourceID
		if id == "" {
			id = SourceID(opts.Server)
		}
		m.sources = append(m.sources, Source{ID: id, Verifier: opts.Server})
		if base.Scopes == nil {
			base.Scopes = opts.Server.RequiredScopes()
		}
	}
	for _, s := range opts.Verifiers {
		if s.ID == "" {
			s.ID = SourceID(s.Verifier)
		}
		m.sources = append(m.sources, s)
		m.verifiers = append(m.verifiers, s.Verifier)
	}
	var ids []string
	for _, s := range m.sources {
		if strings.TrimSpace(s.ID) == "" || strings.TrimSpace(s.ID) != s.ID {
			return nil, errors.New("auth: MultiAuth source IDs must be nonempty strings without outer whitespace")
		}
		if slices.Contains(ids, s.ID) {
			return nil, errors.New("auth: MultiAuth source IDs must be unique; name each distinct source explicitly")
		}
		ids = append(ids, s.ID)
	}
	m.BaseAuthProvider = base
	return m, nil
}

// A SourceDescriber is a provider that describes the configuration that
// identifies it, such as its issuer, without its credentials. [SourceID]
// hashes the description, so two providers for the same issuer get the
// same ID and a provider keeps its ID across restarts.
type SourceDescriber interface {
	SourceDescriptor() map[string]any
}

// SourceID returns the ID a [MultiAuth] gives a source that has none:
// "configured:" and the SHA-256 of the provider's description as sorted,
// compact JSON, which matches Python FastMCP's ID for the same
// configuration. A provider that does not describe itself is identified by
// its Go type.
func SourceID(provider fastmcp.AuthProvider) string {
	var descriptor map[string]any
	if d, ok := provider.(SourceDescriber); ok {
		descriptor = d.SourceDescriptor()
	}
	if len(descriptor) == 0 {
		descriptor = map[string]any{"provider": fmt.Sprintf("%T", provider)}
	}
	sum := sha256.Sum256([]byte(pythonJSON(descriptor)))
	return "configured:" + hex.EncodeToString(sum[:])
}

// SourceDescriptor describes the verifier by its issuers and JWKS URI.
func (v *JWTVerifier) SourceDescriptor() map[string]any {
	descriptor := map[string]any{}
	switch len(v.issuer) {
	case 0:
	case 1:
		descriptor["issuer"] = v.issuer[0]
	default:
		descriptor["issuer"] = slices.Sorted(slices.Values(v.issuer))
	}
	if v.jwks != nil {
		descriptor["jwks_uri"] = v.jwks.uri
	}
	return descriptor
}

// SourceDescriptor describes the verifier by its endpoint.
func (v *IntrospectionTokenVerifier) SourceDescriptor() map[string]any {
	return map[string]any{"introspection_url": v.opts.IntrospectionURL}
}

// SourceDescriptor describes the provider by its verifier's ID.
func (p *RemoteAuthProvider) SourceDescriptor() map[string]any {
	return map[string]any{"token_verifier": SourceID(p.opts.TokenVerifier)}
}

// VerifyToken tries each source in order and returns the first token one
// verifies, with its client ID qualified by the source. When none does, it
// returns the first error that was not a refusal, so a source that is down
// answers 500 rather than 401, or else an error that wraps
// [fastmcp.ErrInvalidToken].
func (m *MultiAuth) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	var unavailable error
	for _, source := range m.sources {
		result, err := source.Verifier.VerifyToken(ctx, token)
		if err != nil && !errors.Is(err, fastmcp.ErrInvalidToken) && unavailable == nil {
			unavailable = err
		}
		if err != nil || result == nil {
			continue
		}
		qualified, err := qualify(source, result)
		if err != nil {
			continue
		}
		return qualified, nil
	}
	if unavailable != nil {
		return nil, unavailable
	}
	return nil, invalid("no source verified the token")
}

// qualify returns a copy of result whose client ID is the JSON list of the
// source ID, the client ID, the issuer, and the subject, as Python writes
// it, and whose original client ID is the one the source reported.
func qualify(source Source, result *fastmcp.VerifiedToken) (*fastmcp.VerifiedToken, error) {
	var issuer, subject any
	if iss, ok := result.Claims["iss"]; ok && iss != nil {
		text, err := pythonText(iss)
		if err != nil {
			return nil, err
		}
		issuer = text
	}
	if result.Subject != "" {
		subject = result.Subject
	}
	out := *result
	out.OriginalClientID = result.ClientID
	if _, nested := source.Verifier.(*MultiAuth); nested && result.OriginalClientID != "" {
		out.OriginalClientID = result.OriginalClientID
	}
	out.ClientID = pythonJSON([]any{source.ID, result.ClientID, issuer, subject})
	return &out, nil
}

// ScopesSupported returns the server's, or the required scopes without a
// server.
func (m *MultiAuth) ScopesSupported() []string {
	if m.server != nil {
		return m.server.ScopesSupported()
	}
	return m.Scopes
}

// ChallengeScopes asks the server, or the only verifier, to choose the
// scopes, and otherwise returns the required scopes.
func (m *MultiAuth) ChallengeScopes(required []string) []string {
	if required == nil {
		required = m.override
	}
	if m.server != nil {
		return m.server.ChallengeScopes(required)
	}
	if len(m.verifiers) == 1 {
		return m.verifiers[0].ChallengeScopes(required)
	}
	if required == nil {
		return m.Scopes
	}
	return required
}

// ResourceURL returns the resource URL from BaseURL and ResourceBaseURL,
// or without them, the server's.
func (m *MultiAuth) ResourceURL(mcpPath string) string {
	if m.server != nil && m.BaseURL == "" && m.ResourceBaseURL == "" {
		return m.server.ResourceURL(mcpPath)
	}
	return m.BaseAuthProvider.ResourceURL(mcpPath)
}

// Routes returns the server's routes, or none without a server. It also
// builds each verifier's routes for mcpPath and drops them, as Python's
// set_mcp_path reaches every verifier, since a verifier may bind itself
// to the path there: an OAuth proxy builds its token issuer, and a
// provider that checks the audience binds it to the resource URL.
func (m *MultiAuth) Routes(mcpPath string) []fastmcp.AuthRoute {
	for _, v := range m.verifiers {
		v.Routes(mcpPath)
	}
	if m.server == nil {
		return nil
	}
	return m.server.Routes(mcpPath)
}

// pythonJSON returns value as Python's json.dumps writes it with compact
// separators: keys sorted, and every character outside printable ASCII
// escaped.
func pythonJSON(value any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// The values are strings, lists, maps, and nil, which always encode.
	_ = enc.Encode(value)
	var out strings.Builder
	for _, r := range strings.TrimSuffix(buf.String(), "\n") {
		switch {
		case r < 0x7f:
			out.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.String()
}
