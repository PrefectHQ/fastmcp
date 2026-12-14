package fastmcp

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// A HandlerOption configures the handler [Server.Handler] returns. Pass
// handler options to [Server.Run] with [WithHandlerOptions].
type HandlerOption func(*handlerConfig)

// protection is whether the Host and Origin checks run when the
// configuration names a mode.
type protection int

const (
	// protectionDefault is protectionAuto, except on a non-loopback bind
	// with no allowlist, where only an Origin is checked against the Host.
	protectionDefault protection = iota
	protectionOn
	protectionAuto
	protectionOff
)

// handlerConfig holds what handler options set. A nil hosts or origins
// means the option was not given, which differs from an empty list.
type handlerConfig struct {
	hosts      []string
	origins    []string
	protection protection
	// bind is the host Run listens on, or "" for a handler that Handler
	// returned, which cannot know where it is served.
	bind string
	// auth protects the endpoint, when it is set; path is where the
	// endpoint is served, which the resource URL of its metadata names.
	auth AuthProvider
	path string
	// maxBody is the most bytes of request body the server reads, or 0
	// for the default.
	maxBody int64
}

func newHandlerConfig(opts []HandlerOption) handlerConfig {
	var c handlerConfig
	for _, o := range opts {
		o(&c)
	}
	return c
}

// guardFor returns the Host and Origin checks for a connection that
// arrived at the address conn, and false when they are off.
func (c handlerConfig) guardFor(conn string) (guard, bool) {
	g := guard{mode: modeAuto, hosts: c.hosts, origins: c.origins, bind: conn}
	switch {
	case c.protection == protectionOff:
		return g, false
	case c.protection == protectionOn:
		g.mode = modeStrict
	case c.originOnly():
		g.mode = modeOriginOnly
	}
	return g, true
}

// originOnly reports whether the configuration leaves only the check that
// an Origin names the Host: a non-loopback bind with no setting at all.
func (c handlerConfig) originOnly() bool {
	return c.protection == protectionDefault && c.hosts == nil && c.origins == nil &&
		c.bind != "" && !isLoopback(c.bind)
}

// AllowedHosts sets the hosts the Host header may name besides the
// loopback names (localhost, 127.0.0.1, and ::1) and the host the server
// binds. A port in the header or the pattern is ignored, and * matches any
// run of characters, so "*.example.com" allows every subdomain and "*"
// allows any host. Giving a list, even an empty one, turns the Host and
// Origin checks on. It replaces the list from
// FASTMCP_HTTP_ALLOWED_HOSTS.
func AllowedHosts(hosts ...string) HandlerOption {
	return func(c *handlerConfig) { c.hosts = append([]string{}, hosts...) }
}

// AllowedOrigins sets the browser origins that may call the server besides
// its own origin, such as "https://app.example.com" or
// "http://localhost:*", which is what the MCP Inspector needs. A missing
// port means the scheme's default, and * matches any run of characters.
// Giving a list, even an empty one, turns the Origin check on. It replaces
// the list from FASTMCP_HTTP_ALLOWED_ORIGINS.
func AllowedOrigins(origins ...string) HandlerOption {
	return func(c *handlerConfig) { c.origins = append([]string{}, origins...) }
}

// HostOriginProtection turns the Host and Origin checks on or off, whatever
// the bind address and allowlists are. With true, every request is checked.
// With false, none is, and the server has no protection against DNS
// rebinding: only do that behind a proxy that enforces the same checks. It
// replaces the mode from FASTMCP_HTTP_HOST_ORIGIN_PROTECTION.
func HostOriginProtection(enabled bool) HandlerOption {
	return func(c *handlerConfig) {
		c.protection = protectionOff
		if enabled {
			c.protection = protectionOn
		}
	}
}

// Auth makes the handler require a bearer token on POST and DELETE, which
// provider verifies, as Python FastMCP's auth= does. A request without one
// gets 401 with a WWW-Authenticate challenge that names the scopes to ask
// for and, when provider serves protected resource metadata, its URL; an
// invalid token gets 401 with error="invalid_token", and a token without
// a required scope gets 403 with error="insufficient_scope", each with
// Python's JSON body. A handler reads the token with [AccessToken].
//
// [WithAuth] sets the same for every handler of a server; Auth replaces it
// for one. [Server.Run] also serves the provider's routes, such as
// /.well-known/oauth-protected-resource/mcp, from the server's root. A
// program that mounts [Server.Handler] itself serves them with
// [AuthRoutes].
func Auth(provider AuthProvider) HandlerOption {
	return func(c *handlerConfig) { c.auth = provider }
}

// MCPPath sets the path the MCP endpoint is served at, by default /mcp.
// [Server.Run] serves the endpoint there, in place of
// FASTMCP_STREAMABLE_HTTP_PATH, and [Auth] builds the resource URL that
// protected resource metadata advertises from it. Give it to
// [Server.Handler] when you mount the handler at another path and use
// Auth.
func MCPPath(path string) HandlerOption {
	return func(c *handlerConfig) { c.path = path }
}

// defaultMaxBody is the default of [MaxRequestBodyBytes], which is
// go-sdk's and Python's.
const defaultMaxBody = mcp.DefaultMaxRequestBodyBytes

// MaxRequestBodyBytes sets the most bytes of request body the server
// reads, 4 MiB by default. The MCP endpoint answers a POST whose body is
// larger with 413 Request Entity Too Large, without reading the rest. The
// routes that [Server.Run] and [Server.Routes] serve beside it get the same
// limit: a handler that reads past it gets an [*http.MaxBytesError].
// MaxRequestBodyBytes panics when n is not positive.
func MaxRequestBodyBytes(n int64) HandlerOption {
	if n <= 0 {
		panic(fmt.Sprintf("fastmcp: MaxRequestBodyBytes: %d is not positive", n))
	}
	return func(c *handlerConfig) { c.maxBody = n }
}

// bodyLimit returns the most bytes of request body the server reads.
func (c handlerConfig) bodyLimit() int64 {
	if c.maxBody == 0 {
		return defaultMaxBody
	}
	return c.maxBody
}

// AuthRoutes returns a handler that serves the routes of provider for an
// MCP endpoint at mcpPath, each at its exact path, and answers 404 Not
// Found for any other path. Mount it at the root of a program that serves
// [Server.Handler] with [Auth] itself, so clients find the protected
// resource metadata where RFC 9728 puts it:
//
//	mux.Handle("/mcp", s.Handler(fastmcp.Auth(provider)))
//	mux.Handle("/.well-known/", fastmcp.AuthRoutes(provider, "/mcp"))
func AuthRoutes(provider AuthProvider, mcpPath string) http.Handler {
	return routeTable(provider.Routes(mcpPath), nil)
}

// routeTable serves each route at its exact path, endpoint first, and 404
// for any other path. An exact comparison, because a ServeMux pattern would
// panic on a path from the environment that is not a valid pattern.
func routeTable(routes []AuthRoute, endpoint *AuthRoute) http.Handler {
	table := map[string]http.Handler{}
	if endpoint != nil {
		table[endpoint.Path] = endpoint.Handler
	}
	for _, route := range routes {
		if _, taken := table[route.Path]; !taken {
			table[route.Path] = route.Handler
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, ok := table[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// authSetup is what the handler reads from an AuthProvider once, before
// serving.
type authSetup struct {
	provider AuthProvider
	routes   []AuthRoute
	// metadataURL is the protected resource metadata URL that challenges
	// advertise, or "" when no route serves it.
	metadataURL string
}

// authSetup returns the auth the configuration asks for, or nil.
func (c handlerConfig) authSetup() *authSetup {
	if c.auth == nil {
		return nil
	}
	path := c.mcpPath()
	a := &authSetup{provider: c.auth, routes: c.auth.Routes(path)}
	// Advertise the metadata URL only when a route serves it, as Python
	// does, so a challenge never points a client at a URL that is 404.
	metadata := ProtectedResourceMetadataURL(c.auth.ResourceURL(path))
	if u, err := url.Parse(metadata); err == nil && metadata != "" {
		for _, route := range a.routes {
			if route.Path == u.EscapedPath() {
				a.metadataURL = metadata
			}
		}
	}
	return a
}

func (c handlerConfig) mcpPath() string {
	if c.path == "" {
		return "/mcp"
	}
	return c.path
}

// Handler returns an HTTP handler that serves the server over stateless
// Streamable HTTP. Mount it at the MCP endpoint, for example with
// mux.Handle("/mcp", s.Handler()).
//
// The handler checks the Host and Origin headers, with the rules of Python
// FastMCP, to protect against DNS rebinding. The address each connection
// arrived at decides: the Host check runs for a connection that arrived
// on a loopback address, and whenever [AllowedHosts] gives a list.
// [AllowedOrigins] turns on the full Origin check. A request whose Host is
// not allowed gets 421, and one whose Origin is not allowed gets 403. The
// loopback names and the address the connection arrived at are allowed
// hosts, and a browser request from the server's own origin passes unless
// only origins are listed.
//
// One check goes beyond Python, because the spec requires a server to
// validate Origin on every connection. When no origins are listed and the
// full check does not apply, a request with an Origin header must have an
// Origin whose host and port equal its Host header, in any case and with a
// missing port read as the scheme's default, and gets 403 otherwise.
// Requests without an Origin pass. Behind a proxy that
// terminates TLS, the server sees http while the browser's Origin says
// https, so list your own https origin with [AllowedOrigins].
// [HostOriginProtection] with false turns every check off.
//
// After the Host and Origin checks, the handler answers methods other
// than POST and DELETE with 405. With [WithAuth] or [Auth], it then
// requires a bearer token for POST and DELETE.
//
// When the server has a random request state secret, Handler logs a
// warning, because another replica behind the same URL could not unseal the
// state this one sends.
//
// Handler does not run the lifespans of the server's extensions and
// providers, because it cannot tell when serving ends. Call [Server.Start]
// before the HTTP server starts and [Server.Shutdown] after it shuts down;
// [Server.Run] does both.
func (s *Server) Handler(opts ...HandlerOption) http.Handler {
	cfg := newHandlerConfig(append(s.serverHandlerOptions(), opts...))
	return cfg.guarded(s.endpoint(cfg.authSetup(), cfg.bodyLimit()))
}

// serverHandlerOptions returns the handler options that server options
// imply, to come before the caller's so that the caller's win.
func (s *Server) serverHandlerOptions() []HandlerOption {
	if s.cfg.auth == nil {
		return nil
	}
	return []HandlerOption{Auth(s.cfg.auth)}
}

// endpoint returns the MCP endpoint, behind the bearer check when auth is
// set, reading at most limit bytes of each request body.
//
// Python's stateless endpoint routes POST and DELETE alone, and Starlette
// answers any other method with 405 before the bearer check, so this does
// too. A stateless endpoint has no session for a DELETE to end, so go-sdk
// answers one with 405 too, and both name POST as the only method allowed.
func (s *Server) endpoint(auth *authSetup, limit int64) http.Handler {
	s.markServing()
	if s.randomStateKey() {
		s.logger().Warn("fastmcp: the request state secret is random for this process; " +
			"set FASTMCP_REQUEST_STATE_KEY or use WithStateKey so that every replica can unseal request state")
	}
	// push.Handler wraps each POST's response writer so that the request's
	// handlers can push notifications go-sdk has no API for.
	h := s.taggedHTTP(push.Handler(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		// The guard replaces the SDK's own loopback check, which refuses
		// every Host that is not a loopback name and so would also refuse
		// the hosts AllowedHosts lists.
		&mcp.StreamableHTTPOptions{
			Stateless: true, PropagateRequestCancellation: true, DisableLocalhostProtection: true,
			MaxRequestBodyBytes: limit,
		},
	), s.pushTimeout()))
	h = s.posted(h, limit)
	if auth != nil {
		h = newBearer(auth.provider, auth.metadataURL, h)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		h.ServeHTTP(w, s.stopWithHTTPServer(r))
	})
}

// guarded returns h behind the Host and Origin checks.
func (c handlerConfig) guarded(h http.Handler) http.Handler {
	return c.guardedBy(h, false)
}

// providerRoutes puts each of a provider's routes behind the Host and
// Origin checks. Reading the public metadata, a GET, HEAD, or OPTIONS
// request to a /.well-known/oauth- path, gets Python FastMCP's checks alone,
// so a browser client on another origin can read it wherever Python lets
// it. Every other request gets the MCP endpoint's checks, so a route that
// acts on a request, such as a token or registration endpoint, refuses an
// Origin that does not name the Host. Such a route still needs its own
// CSRF rules.
func (c handlerConfig) providerRoutes(routes []AuthRoute) []AuthRoute {
	guarded := make([]AuthRoute, len(routes))
	for i, route := range routes {
		guarded[i] = AuthRoute{Path: route.Path, Handler: c.guarded(route.Handler)}
		if strings.HasPrefix(route.Path, "/.well-known/oauth-") {
			guarded[i].Handler = c.readable(route.Handler)
		}
	}
	return guarded
}

// guardedBy returns h behind the Host and Origin checks, Python FastMCP's
// alone when pythonOnly is set.
func (c handlerConfig) guardedBy(h http.Handler, pythonOnly bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Each connection's own address decides, as Python FastMCP does
		// with the server address uvicorn reads from the socket, so a
		// server bound to every interface still checks the connections
		// that arrive on loopback, which is how DNS rebinding reaches it.
		g, on := c.guardFor(connectionHost(r))
		g.pythonOnly = pythonOnly
		if on && g.refusal(w, r) {
			return
		}
		h.ServeHTTP(w, r)
	})
}

// connectionHost returns the host of the address r arrived at, or "" when
// the server does not say.
func connectionHost(r *http.Request) string {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}
