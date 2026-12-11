package fastmcp

import (
	"context"
	"net/http"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A Telemetry records the requests a server handles, at the two places
// Python FastMCP opens its spans: around the whole request, and where the
// server routes it to a component. The otel module implements it with
// OpenTelemetry spans; set one with [WithTelemetry].
type Telemetry interface {
	// Request runs around each request and notification s receives,
	// outside its middleware chain, on the goroutine that serves the
	// request. It sees the error the chain returned, before s turns it
	// into what the client receives, which [Server.ErrorResponse] returns,
	// and a panic in the chain passes through it.
	Request(ctx context.Context, s *Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
	// Route runs around a request once it has passed every middleware
	// layer of s, as s routes it, and sees the error the component
	// returned before s turns it into what the client sees. It runs again
	// inside the request for a server mounted on s, with that server as s,
	// and for each in-process call a handler makes, such as
	// [ReadResource].
	Route(ctx context.Context, s *Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
}

// WithTelemetry records the server's requests with t. Servers mounted on
// this one, and the in-process calls of its handlers, are recorded with t
// too, inside the request that reached them. It panics when t is nil.
func WithTelemetry(t Telemetry) ServerOption {
	if t == nil {
		panic("fastmcp: WithTelemetry: the telemetry is nil")
	}
	return func(c *serverConfig) { c.telemetry = t }
}

// Name returns the name the server was built with.
func (s *Server) Name() string { return s.name }

type (
	telemetryKey struct{}
	// untracedKey marks work the server does for itself, which is not a
	// request of its own, such as the lists a subscriptions/listen stream
	// computes to screen changes, or a manifest.
	untracedKey struct{}
)

// untraced returns ctx with no Telemetry recording what runs in it.
func untraced(ctx context.Context) context.Context {
	return context.WithValue(ctx, untracedKey{}, true)
}

// telemetryFor returns the Telemetry that records requests to s in ctx:
// the one of the request that reached s, so a mounted server is recorded
// as part of its parent's request, or else the one s was built with.
func (s *Server) telemetryFor(ctx context.Context) (Telemetry, bool) {
	if ctx.Value(untracedKey{}) != nil {
		return nil, false
	}
	if t, ok := ctx.Value(telemetryKey{}).(Telemetry); ok {
		return t, true
	}
	return s.cfg.telemetry, s.cfg.telemetry != nil
}

// traced runs serve for one request the server received, inside the
// Request of its Telemetry, if it has one.
func (s *Server) traced(ctx context.Context, method string, req mcp.Request, serve mcp.MethodHandler) (mcp.Result, error) {
	t := s.cfg.telemetry
	if t == nil {
		return serve(ctx, method, req)
	}
	return t.Request(context.WithValue(ctx, telemetryKey{}, t), s, method, req, serve)
}

// routed returns terminal wrapped in the Route of the Telemetry that
// records requests to s in ctx, or terminal itself when there is none.
func (s *Server) routed(ctx context.Context, terminal mcp.MethodHandler) mcp.MethodHandler {
	t, ok := s.telemetryFor(ctx)
	if !ok {
		return terminal
	}
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return t.Route(ctx, s, method, req, terminal)
	}
}

type httpVersionKey struct{}

// withHTTPVersion returns ctx carrying the HTTP version of r, which
// HTTPVersion returns.
func withHTTPVersion(ctx context.Context, r *http.Request) context.Context {
	version := strconv.Itoa(r.ProtoMajor) + "." + strconv.Itoa(r.ProtoMinor)
	if r.ProtoMajor >= 2 && r.ProtoMinor == 0 {
		version = strconv.Itoa(r.ProtoMajor)
	}
	return context.WithValue(ctx, httpVersionKey{}, version)
}

// HTTPVersion returns the HTTP version of the request being handled, such
// as "1.1" or "2", as OpenTelemetry's network.protocol.version and Python
// FastMCP's spans report it. It returns "" for a request that did not
// arrive over HTTP.
func HTTPVersion(ctx context.Context) string {
	version, _ := ctx.Value(httpVersionKey{}).(string)
	return version
}
