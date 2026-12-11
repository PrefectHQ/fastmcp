package providers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// The well-known paths of Descope's discovery documents.
const (
	descopeOpenIDPath = "/.well-known/openid-configuration"
	descopeOAuthPath  = "/.well-known/oauth-authorization-server"
)

// DescopeOptions configure [NewDescope]. Give ConfigURL, or ProjectID and
// DescopeBaseURL.
type DescopeOptions struct {
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// ConfigURL is a Descope discovery document: a project's, such as
	// https://api.descope.com/v1/apps/P2abc/.well-known/openid-configuration,
	// which Descope recommends, or an MCP server's, such as
	// https://api.descope.com/v1/apps/agentic/P2abc/M123/.well-known/openid-configuration.
	// It takes the place of ProjectID and DescopeBaseURL.
	ConfigURL string
	// ProjectID and DescopeBaseURL, such as P2abc and
	// https://api.descope.com, name the project when ConfigURL is empty.
	// DescopeBaseURL without a scheme is taken as https.
	ProjectID      string
	DescopeBaseURL string
	// RequiredScopes are the scopes every token must grant. When
	// ScopesSupported is nil they are also advertised.
	RequiredScopes []string
	// ScopesSupported are the scopes protected resource metadata
	// advertises. When it, RequiredScopes, and the scopes TokenVerifier
	// supports are all empty, the metadata advertises the scopes_supported
	// of the discovery document, fetched when a client first asks.
	ScopesSupported []string
	// ResourceName and ResourceDocumentation describe the server in
	// protected resource metadata.
	ResourceName          string
	ResourceDocumentation string
	// TokenVerifier, when set, verifies tokens in place of a verifier of
	// the project's JWTs.
	TokenVerifier fastmcp.AuthProvider
	// HTTPClient fetches the JWKS and Descope's documents. Nil means a
	// client with a 10-second timeout that follows no redirects for the
	// discovery document, and the defaults of package auth otherwise.
	HTTPClient *http.Client
	// Logger receives why the scopes could not be discovered. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A Descope provider is an [auth.RemoteAuthProvider] for a Descope
// project, which registers MCP clients itself with dynamic client
// registration: Python FastMCP's DescopeProvider. It accepts a token from
// any issuer of the project: the project's own, an MCP server's, or a
// tenant's, the last used by cross-app access. Each is signed with the
// project's keys and names the project as its audience, so which one a
// token names does not change what it may reach.
type Descope struct {
	*auth.RemoteAuthProvider
	opts DescopeOptions
	// issuer is the authorization server protected resource metadata
	// advertises.
	issuer string
	// scopes, when not nil, discovers the advertised scopes.
	scopes *descopeScopes
}

// NewDescope returns a provider for a Descope project, or an error when
// neither ConfigURL nor both ProjectID and DescopeBaseURL are given, or
// the project ID is not in ConfigURL. It makes no request.
func NewDescope(opts DescopeOptions) (*Descope, error) {
	var base, project, issuer, openID string
	switch {
	case opts.ConfigURL != "":
		var err error
		if base, project, issuer, openID, err = descopeParseConfigURL(opts.ConfigURL); err != nil {
			return nil, err
		}
	case opts.ProjectID != "" && opts.DescopeBaseURL != "":
		project = opts.ProjectID
		base = strings.TrimSuffix(opts.DescopeBaseURL, "/")
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			base = "https://" + base
		}
		issuer = base + "/v1/apps/" + project
		openID = issuer + descopeOpenIDPath
	default:
		return nil, errors.New("providers: Descope needs a ConfigURL, or both a ProjectID and a DescopeBaseURL")
	}
	projectIssuer := base + "/v1/apps/" + project
	metadataURLs := []string{strings.Replace(openID, descopeOpenIDPath, descopeOAuthPath, 1)}
	if projectMetadata := projectIssuer + descopeOAuthPath; projectMetadata != metadataURLs[0] {
		metadataURLs = append(metadataURLs, projectMetadata)
	}
	logger := cmp.Or(opts.Logger, slog.Default())
	verifier := opts.TokenVerifier
	discover := opts.ScopesSupported == nil && opts.RequiredScopes == nil && (verifier == nil || len(verifier.ScopesSupported()) == 0)
	if verifier == nil {
		verifier = &descopeVerifier{
			// The issuer is checked below, against every issuer of the
			// project; a JWKS URI and RS256 always make a verifier.
			JWTVerifier: must.Value(auth.NewJWTVerifier(auth.JWTOptions{
				JWKSURI:        base + "/" + project + "/.well-known/jwks.json",
				Algorithm:      "RS256",
				Audience:       []string{project},
				RequiredScopes: opts.RequiredScopes,
				HTTPClient:     opts.HTTPClient,
				Logger:         logger,
			})),
			projectIssuer: projectIssuer,
			agenticIssuer: base + "/v1/apps/agentic/" + project,
		}
	}
	p, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:                   verifier,
		AuthorizationServers:            []string{issuer},
		BaseURL:                         strings.TrimSuffix(opts.BaseURL, "/"),
		ScopesSupported:                 opts.ScopesSupported,
		RequiredScopes:                  opts.RequiredScopes,
		ResourceName:                    opts.ResourceName,
		ResourceDocumentation:           opts.ResourceDocumentation,
		AuthorizationServerMetadataURLs: metadataURLs,
		AuthorizationServerName:         "Descope",
		HTTPClient:                      opts.HTTPClient,
		Logger:                          logger,
	})
	if err != nil {
		return nil, err
	}
	d := &Descope{RemoteAuthProvider: p, opts: opts, issuer: issuer}
	if discover {
		d.scopes = &descopeScopes{url: openID, client: apiClient(opts.HTTPClient, 0), logger: logger}
	}
	return d, nil
}

// descopeParseConfigURL returns the Descope base URL, the project ID, the
// issuer, and the OpenID configuration URL that configURL names.
func descopeParseConfigURL(configURL string) (base, project, issuer, openID string, err error) {
	openID = strings.TrimSuffix(configURL, "/")
	if !strings.HasSuffix(openID, descopeOpenIDPath) {
		openID += descopeOpenIDPath
	}
	issuer = strings.TrimSuffix(openID, descopeOpenIDPath)
	u, err := url.Parse(issuer)
	if err != nil {
		return "", "", "", "", fmt.Errorf("providers: the Descope ConfigURL does not parse: %w", err)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for _, marker := range []string{"agentic", "apps"} {
		if i := slices.Index(parts, marker); i >= 0 {
			if i+1 < len(parts) {
				project = parts[i+1]
			}
			break
		}
	}
	if project == "" {
		return "", "", "", "", fmt.Errorf("providers: could not extract the Descope project ID from the ConfigURL %s", issuer)
	}
	return u.Scheme + "://" + u.Host, project, issuer, openID, nil
}

// descopeVerifier verifies a Descope project's JWTs, accepting every
// issuer the project mints tokens under.
type descopeVerifier struct {
	*auth.JWTVerifier
	projectIssuer string
	agenticIssuer string
}

// VerifyToken verifies token, and refuses an issuer outside the project.
func (v *descopeVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.JWTVerifier.VerifyToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if iss, _ := verified.Claims["iss"].(string); !v.acceptsIssuer(iss) {
		return nil, fmt.Errorf("%w: the issuer %v is not of the Descope project", fastmcp.ErrInvalidToken, verified.Claims["iss"])
	}
	return verified, nil
}

// acceptsIssuer reports whether iss is the project's issuer, or one more
// path segment below the project's or its agentic issuer, such as an MCP
// server's or a tenant's.
func (v *descopeVerifier) acceptsIssuer(iss string) bool {
	if iss == v.projectIssuer {
		return true
	}
	for _, prefix := range []string{v.agenticIssuer, v.projectIssuer} {
		if rest, ok := strings.CutPrefix(iss, prefix+"/"); ok {
			if segment := strings.Trim(rest, "/"); segment != "" && !strings.Contains(segment, "/") {
				return true
			}
		}
	}
	return false
}

// descopeRetryAfter is how long after a failed discovery no request
// fetches again, as the metadata forwarding in package auth waits, so an
// unauthenticated metadata route cannot turn each request into a request
// to Descope while discovery fails.
const descopeRetryAfter = 5 * time.Second

// descopeScopes discovers the scopes a Descope project supports. A
// discovery that succeeds is kept for the provider's life; after one that
// fails, the next request tries again once descopeRetryAfter has passed.
// Requests that arrive during a fetch wait for it rather than fetch too.
type descopeScopes struct {
	url    string
	client *http.Client
	logger *slog.Logger

	mu      sync.Mutex
	done    bool
	scopes  []string
	retryAt time.Time
	// fetching is closed when the fetch in flight ends, or is nil.
	fetching chan struct{}
}

// get returns the scopes, and whether discovery has succeeded. A caller
// that waits for another's fetch stops waiting when ctx ends.
func (d *descopeScopes) get(ctx context.Context) ([]string, bool) {
	d.mu.Lock()
	switch {
	case d.done || time.Now().Before(d.retryAt):
		defer d.mu.Unlock()
		return d.scopes, d.done
	case d.fetching != nil:
		fetching := d.fetching
		d.mu.Unlock()
		select {
		case <-fetching:
		case <-ctx.Done():
			return nil, false
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.scopes, d.done
	}
	fetching := make(chan struct{})
	d.fetching = fetching
	d.mu.Unlock()
	// The fetch serves every waiter, so it does not end with the request
	// that started it; the client's timeout bounds it.
	scopes, ok := d.fetch(context.WithoutCancel(ctx))
	d.mu.Lock()
	defer d.mu.Unlock()
	if ok {
		d.scopes, d.done = scopes, true
	} else {
		d.retryAt = time.Now().Add(descopeRetryAfter)
	}
	d.fetching = nil
	close(fetching)
	return d.scopes, d.done
}

// fetch reads scopes_supported from the discovery document: its strings,
// or an empty list when it is one. A document whose scopes_supported is
// missing, not a list, or holds no strings counts as a failure.
func (d *descopeScopes) fetch(ctx context.Context) ([]string, bool) {
	// The URL extends the issuer, which NewRemoteAuthProvider parsed.
	req := must.Value(http.NewRequestWithContext(ctx, http.MethodGet, d.url, http.NoBody))
	resp, err := send(d.client, req)
	if err != nil {
		d.logger.Warn("Failed to fetch Descope OpenID configuration", "url", d.url, "error", err)
		return nil, false
	}
	if resp.status < 200 || resp.status > 299 {
		d.logger.Warn("Failed to fetch Descope OpenID configuration", "url", d.url, "status", resp.status)
		return nil, false
	}
	var doc struct {
		ScopesSupported []any `json:"scopes_supported"`
	}
	if json.Unmarshal(resp.body, &doc) != nil || doc.ScopesSupported == nil {
		return nil, false
	}
	scopes := []string{}
	for _, s := range doc.ScopesSupported {
		if str, ok := s.(string); ok {
			scopes = append(scopes, str)
		}
	}
	if len(doc.ScopesSupported) > 0 && len(scopes) == 0 {
		return nil, false
	}
	return scopes, true
}

// Routes returns the provider's routes for the MCP endpoint at mcpPath.
// When the scopes are discovered, the protected resource metadata route
// fetches them on a request until a fetch succeeds, and until then tells
// clients not to cache the metadata. Building the routes makes no request.
func (p *Descope) Routes(mcpPath string) []fastmcp.AuthRoute {
	routes := p.RemoteAuthProvider.Routes(mcpPath)
	if p.scopes == nil || len(routes) == 0 {
		return routes
	}
	resource := p.ResourceURL(mcpPath)
	routes[0].Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var scopes []string
		discovered := false
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			scopes, discovered = p.scopes.get(r.Context())
		}
		// The same metadata, with other scopes, made the route above.
		route := must.Value(auth.NewProtectedResourceRoute(auth.ProtectedResourceMetadata{
			Resource:              resource,
			AuthorizationServers:  []string{p.issuer},
			ScopesSupported:       scopes,
			ResourceName:          p.opts.ResourceName,
			ResourceDocumentation: p.opts.ResourceDocumentation,
		}))
		if !discovered {
			w = descopeNoStore{w}
		}
		route.Handler.ServeHTTP(w, r)
	})
	return routes
}

// descopeNoStore marks a response as not to be cached, so a client asks
// again for metadata whose scopes could not be discovered yet.
type descopeNoStore struct {
	http.ResponseWriter
}

func (w descopeNoStore) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w descopeNoStore) Write(b []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store")
	return w.ResponseWriter.Write(b)
}
