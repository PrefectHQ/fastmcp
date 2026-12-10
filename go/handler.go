package fastmcp

import (
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Handler returns an HTTP handler that serves the server over stateless
// Streamable HTTP. Mount it at the MCP endpoint, for example with
// mux.Handle("/mcp", s.Handler()).
//
// The handler refuses cross-origin browser requests, and requests that
// reach a loopback address with a Host header that is not a loopback name.
//
// When the server has a random request state secret, Handler logs a
// warning, because another replica behind the same URL could not unseal the
// state this one sends.
func (s *Server) Handler() http.Handler {
	s.markServing()
	if s.randomStateKey() {
		s.logger().Warn("fastmcp: the request state secret is random for this process; " +
			"set FASTMCP_REQUEST_STATE_KEY or use WithStateKey so that every replica can unseal request state")
	}
	h := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		&mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true},
	)
	return http.NewCrossOriginProtection().Handler(h)
}
