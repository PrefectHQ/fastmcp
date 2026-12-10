package fastmcp

import (
	"net"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A HandlerOption configures the handler [Server.Handler] returns. Pass
// handler options to [Server.Run] with [WithHandlerOptions].
type HandlerOption func(*handlerConfig)

// protection is whether the Host and Origin checks run when the
// configuration names a mode.
type protection int

const (
	// protectionDefault is the same as protectionAuto, and differs only in
	// that Run warns when it leaves the Host check off.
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
}

func newHandlerConfig(opts []HandlerOption) handlerConfig {
	var c handlerConfig
	for _, o := range opts {
		o(&c)
	}
	return c
}

// guardFor returns the Host and Origin checks for a connection that
// arrived at the address bind, and false when they are off.
func (c handlerConfig) guardFor(bind string) (guard, bool) {
	g := guard{mode: modeAuto, hosts: c.hosts, origins: c.origins, bind: bind}
	if c.protection == protectionOff {
		return g, false
	}
	if c.protection == protectionOn {
		g.mode = modeStrict
	}
	return g, true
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
// Origin whose host and port equal its Host header, and gets 403
// otherwise. Requests without an Origin pass. Behind a proxy that
// terminates TLS, the server sees http while the browser's Origin says
// https, so list your own https origin with [AllowedOrigins].
// [HostOriginProtection] with false turns every check off.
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
	return s.handler(newHandlerConfig(opts))
}

func (s *Server) handler(cfg handlerConfig) http.Handler {
	s.markServing()
	if s.randomStateKey() {
		s.logger().Warn("fastmcp: the request state secret is random for this process; " +
			"set FASTMCP_REQUEST_STATE_KEY or use WithStateKey so that every replica can unseal request state")
	}
	h := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		// The guard replaces the SDK's own loopback check, which refuses
		// every Host that is not a loopback name and so would also refuse
		// the hosts AllowedHosts lists.
		&mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true, DisableLocalhostProtection: true},
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Each connection's own address decides, as Python FastMCP does
		// with the server address uvicorn reads from the socket, so a
		// server bound to every interface still checks the connections
		// that arrive on loopback, which is how DNS rebinding reaches it.
		if g, on := cfg.guardFor(connectionHost(r)); on && g.refusal(w, r) {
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
