package fastmcp

import (
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A HandlerOption configures the handler [Server.Handler] returns. Pass
// handler options to [Server.Run] with [WithHandlerOptions].
type HandlerOption func(*http.CrossOriginProtection)

// TrustedOrigins lets browser clients served from the given origins, such
// as "http://localhost:6274" for the MCP Inspector, through the handler's
// cross-origin check. An origin is a scheme, a host, and an optional port,
// with no path. Handler panics on an origin that is not one.
func TrustedOrigins(origins ...string) HandlerOption {
	return func(p *http.CrossOriginProtection) {
		for _, origin := range origins {
			if err := p.AddTrustedOrigin(origin); err != nil {
				panic(fmt.Sprintf("fastmcp: trusted origin %q: %v", origin, err))
			}
		}
	}
}

// Handler returns an HTTP handler that serves the server over stateless
// Streamable HTTP. Mount it at the MCP endpoint, for example with
// mux.Handle("/mcp", s.Handler()).
//
// The handler refuses cross-origin browser requests, except from the
// origins [TrustedOrigins] names, and requests that reach a loopback
// address with a Host header that is not a loopback name.
//
// When the server has a random request state secret, Handler logs a
// warning, because another replica behind the same URL could not unseal the
// state this one sends.
func (s *Server) Handler(opts ...HandlerOption) http.Handler {
	s.markServing()
	if s.randomStateKey() {
		s.logger().Warn("fastmcp: the request state secret is random for this process; " +
			"set FASTMCP_REQUEST_STATE_KEY or use WithStateKey so that every replica can unseal request state")
	}
	h := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		&mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true},
	)
	protection := http.NewCrossOriginProtection()
	for _, o := range opts {
		o(protection)
	}
	return protection.Handler(h)
}
