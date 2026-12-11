package fastmcp

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// httpState holds what a server serves over HTTP beside its MCP endpoint.
type httpState struct {
	mu     sync.Mutex
	routes []customRoute
	card   *ServerCardConfig
}

// A customRoute is a route that [Server.Handle] added.
type customRoute struct {
	path    string
	handler http.Handler
	public  bool
}

// A RouteOption configures a route that [Server.Handle] or
// [Server.HandleFunc] adds.
type RouteOption func(*customRoute)

// PublicRoute lets a browser page on any origin send the route GET, HEAD,
// and OPTIONS requests, for a document such pages read, such as a status
// page. Those requests get Python FastMCP's Host and Origin checks alone,
// without the check that an Origin names the Host, as reading protected
// resource metadata does. Every other method gets the MCP endpoint's
// checks.
func PublicRoute() RouteOption {
	return func(r *customRoute) { r.public = true }
}

// Handle adds an HTTP route that serves handler at path beside the MCP
// endpoint, as Python FastMCP's custom_route does, for a health check, a
// status page, or a webhook receiver. Only HTTP serves it: [Server.Run]
// serves it at path from the root, and [Server.Routes] returns it for a
// program that mounts [Server.Handler] itself. A server's routes come with
// it when it is mounted with [Server.Mount], and the parent's route wins a
// path both have.
//
// The route needs no bearer token, even when the server has an auth
// provider, so a load balancer can reach a health check. It gets the MCP
// endpoint's Host and Origin checks, so a browser page on another origin
// cannot send it requests; [PublicRoute] relaxes that for reading. Its
// request body is limited as the endpoint's is; see
// [MaxRequestBodyBytes].
//
// handler answers every method; check r.Method to refuse one. The path is
// matched exactly, and must start with /. It is not a [http.ServeMux]
// pattern: a segment that starts with : or *, or a { or }, is refused,
// and a handler that needs the rest of the path reads it from its request.
// Paths are compared without a trailing slash, so /health and /health/
// are one path, and a route at the endpoint's path plus a slash is
// refused. Handle panics when handler is nil, when the path is not usable,
// and when the server already has a route at it. Serving returns an error
// when a route has the endpoint's path, its Server Card's, or an auth
// provider route's.
func (s *Server) Handle(path string, handler http.Handler, opts ...RouteOption) {
	if handler == nil {
		panic("fastmcp: Handle: the handler is nil")
	}
	if problem := pathProblem(path); problem != "" {
		panic(fmt.Sprintf("fastmcp: route %q: %s", path, problem))
	}
	route := customRoute{path: path, handler: handler}
	for _, o := range opts {
		o(&route)
	}
	s.http.mu.Lock()
	defer s.http.mu.Unlock()
	for _, r := range s.http.routes {
		if routeKey(r.path) == routeKey(path) {
			panic(fmt.Sprintf("fastmcp: route %q: the server already has a route at this path", path))
		}
	}
	s.http.routes = append(s.http.routes, route)
}

// HandleFunc adds an HTTP route that serves handler at path, as
// [Server.Handle] does.
func (s *Server) HandleFunc(path string, handler func(http.ResponseWriter, *http.Request), opts ...RouteOption) {
	if handler == nil {
		panic("fastmcp: HandleFunc: the handler is nil")
	}
	s.Handle(path, http.HandlerFunc(handler), opts...)
}

// pathProblem returns why path cannot be a route's exact path, or "".
func pathProblem(path string) string {
	switch {
	case !strings.HasPrefix(path, "/"):
		return "the path does not start with /"
	case slices.ContainsFunc(strings.Split(path, "/"), func(segment string) bool {
		return strings.HasPrefix(segment, ":") || strings.HasPrefix(segment, "*")
	}):
		return "a path segment starts with : or *, which reads as a pattern"
	case strings.ContainsAny(path, "{}"):
		return "the path has { or }, which reads as a pattern"
	}
	return ""
}

// routeKey is path as routes compare it: without a trailing slash.
func routeKey(path string) string {
	if trimmed := strings.TrimRight(path, "/"); trimmed != "" {
		return trimmed
	}
	return "/"
}

// customRoutes returns the server's routes, then those of the servers
// mounted on it, depth first, less any at a path an earlier one has, as
// Python FastMCP's parent routes come first and win.
func (s *Server) customRoutes() []customRoute {
	var routes []customRoute
	seen := map[string]bool{}
	pending := []*Server{s}
	for len(pending) > 0 {
		server := pending[0]
		pending = pending[1:]
		server.http.mu.Lock()
		own := slices.Clone(server.http.routes)
		server.http.mu.Unlock()
		for _, route := range own {
			if !seen[routeKey(route.path)] {
				seen[routeKey(route.path)] = true
				routes = append(routes, route)
			}
		}
		var children []*Server
		for _, p := range server.currentProviders() {
			children = append(children, servedServers(p)...)
		}
		pending = append(children, pending...)
	}
	return routes
}

// Routes returns a handler that serves what [Server.Run] serves beside
// the MCP endpoint, each at its exact path from the root, and answers 404
// Not Found for any other path: the routes that [Server.Handle] added, the
// Server Card that [WithServerCard] publishes, and, with [WithAuth] or
// [Auth] in opts, the auth provider's routes. Mount it at the root of a
// program that serves [Server.Handler] itself, with the same options:
//
//	routes, err := s.Routes(fastmcp.MCPPath("/mcp"))
//	mux.Handle("/mcp", s.Handler(fastmcp.MCPPath("/mcp")))
//	mux.Handle("/", routes)
//
// Each route gets the Host and Origin checks that Run gives it, and the
// body limit of [MaxRequestBodyBytes]. Routes returns an error when a route
// has the endpoint's path, its card's, or an auth route's, or when the
// card's configuration cannot make a valid card.
func (s *Server) Routes(opts ...HandlerOption) (http.Handler, error) {
	hc := newHandlerConfig(append(s.serverHandlerOptions(), opts...))
	routes, err := s.sideRoutes(hc, hc.authSetup())
	if err != nil {
		return nil, err
	}
	return hc.guardedBy(routeTable(routes, nil), true), nil
}

// sideRoutes returns every route served beside the endpoint that hc
// describes: the provider's, the card, and the custom routes, each behind
// its Host and Origin checks and the body limit.
func (s *Server) sideRoutes(hc handlerConfig, auth *authSetup) ([]AuthRoute, error) {
	path := hc.mcpPath()
	reserved := map[string]string{routeKey(path): "the MCP endpoint has this path"}
	var routes []AuthRoute
	if auth != nil {
		for _, route := range hc.providerRoutes(auth.routes) {
			reserved[routeKey(route.Path)] = "an auth provider route has this path"
			routes = append(routes, AuthRoute{Path: route.Path, Handler: hc.limited(route.Handler)})
		}
	}
	s.http.mu.Lock()
	card := s.http.card
	s.http.mu.Unlock()
	if card != nil {
		served, err := s.cardRoute(*card, path)
		if err != nil {
			return nil, err
		}
		reserved[routeKey(served.Path)] = "the MCP endpoint's Server Card has this path"
		routes = append(routes, AuthRoute{Path: served.Path, Handler: hc.guardedBy(served.Handler, true)})
	}
	var problems []error
	for _, route := range s.customRoutes() {
		if why, taken := reserved[routeKey(route.path)]; taken {
			problems = append(problems, fmt.Errorf("fastmcp: route %q: %s", route.path, why))
			continue
		}
		h := hc.guarded(route.handler)
		if route.public {
			h = hc.readable(route.handler)
		}
		routes = append(routes, AuthRoute{Path: route.path, Handler: hc.limited(h)})
	}
	// Run and Shutdown wait for these handlers as they wait for the MCP
	// endpoint's, so a route such as a webhook never runs after the
	// program has closed what it uses.
	for i := range routes {
		routes[i].Handler = s.running.serving(routes[i].Handler)
	}
	return routes, errors.Join(problems...)
}

// readable returns h behind the Host and Origin checks, with only Python
// FastMCP's for a GET, HEAD, or OPTIONS request, which reads.
func (c handlerConfig) readable(h http.Handler) http.Handler {
	strict, lenient := c.guarded(h), c.guardedBy(h, true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			lenient.ServeHTTP(w, r)
		default:
			strict.ServeHTTP(w, r)
		}
	})
}

// limited returns h with its request body cut off at the body limit; a
// handler that reads past it gets an [*http.MaxBytesError].
func (c handlerConfig) limited(h http.Handler) http.Handler {
	limit := c.bodyLimit()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		h.ServeHTTP(w, r)
	})
}
