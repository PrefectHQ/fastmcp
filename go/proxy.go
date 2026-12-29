package fastmcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A ProxyTarget is the backend server a proxy forwards to: [ProxyURL],
// [ProxyCommand], or [ProxyTransport] returns one.
type ProxyTarget struct {
	// open returns the transport of one connection to the backend, made
	// for the front request in front. b is the session the connection
	// will belong to.
	open func(front context.Context, b *backendSession) mcp.Transport
	// shared says that one connection serves every front request, for a
	// backend that can be started only once at a time, such as a program
	// on stdio.
	shared bool
	// startTimeout limits how long a shared connection may take to start.
	startTimeout time.Duration
}

// ProxyURL returns the target of a backend served over Streamable HTTP at
// endpoint, such as "http://127.0.0.1:8000/mcp". The proxy opens a new
// connection for each request it forwards, so the backend sees the
// headers of the request it answers and sends its log messages and
// progress for that request alone.
//
// By default each connection carries the front request's HTTP headers,
// as Python FastMCP's proxy forwards them, except those that describe one
// HTTP hop or one MCP connection: Host, Content-Length, Content-Type,
// Accept, Connection and the other hop-by-hop headers, Cookie,
// Proxy-Authorization, Proxy-Authenticate, Proxy-Connection,
// Last-Event-ID, and every Mcp- header. Authorization is
// forwarded only when the proxy did not verify a token for the request:
// a token the proxy accepted was issued for the proxy, and an MCP server
// must not pass it on. Use [WithoutForwardedHeaders] to send only the
// headers [WithBackendHeader] sets.
//
// A message from the backend may be at most 1 MiB, the size of an event
// Python FastMCP's HTTP client accepts; a larger one fails the request.
func ProxyURL(endpoint string, opts ...ProxyURLOption) ProxyTarget {
	cfg := proxyURLConfig{forward: true, headers: http.Header{}}
	for _, o := range opts {
		o(&cfg)
	}
	origin := originOf(endpoint)
	return ProxyTarget{open: func(front context.Context, _ *backendSession) mcp.Transport {
		headers := cfg.headers.Clone()
		if cfg.forward {
			for name, values := range forwardableHeaders(front) {
				if _, configured := headers[name]; !configured {
					headers[name] = values
				}
			}
		}
		return &mcp.StreamableClientTransport{
			Endpoint:             endpoint,
			HTTPClient:           withBackendHeaders(cfg.client, origin, headers),
			DisableStandaloneSSE: true,
			MaxEventSize:         maxBackendMessage,
		}
	}}
}

// A ProxyURLOption configures the target [ProxyURL] returns.
type ProxyURLOption func(*proxyURLConfig)

type proxyURLConfig struct {
	client  *http.Client
	headers http.Header
	forward bool
}

// WithBackendHeader sends a header with every request to the backend,
// in place of a front request's header of the same name. It panics on
// a header the MCP transport sets: Accept, Content-Type, and every name
// that starts with Mcp-.
func WithBackendHeader(name, value string) ProxyURLOption {
	if reservedHeader(name) {
		panic(fmt.Sprintf("fastmcp: WithBackendHeader(%q): the MCP transport sets this header", name))
	}
	return func(c *proxyURLConfig) { c.headers.Set(name, value) }
}

// WithBackendHTTPClient sets the HTTP client that sends requests to the
// backend, for TLS settings or timeouts. The default is
// [http.DefaultClient]. The client itself is not changed.
func WithBackendHTTPClient(client *http.Client) ProxyURLOption {
	return func(c *proxyURLConfig) { c.client = client }
}

// WithoutForwardedHeaders stops the proxy from forwarding the front
// request's headers, so the backend receives only those that
// [WithBackendHeader] sets.
func WithoutForwardedHeaders() ProxyURLOption {
	return func(c *proxyURLConfig) { c.forward = false }
}

// ProxyTransport returns the target of a backend reached through t, which
// the proxy connects once for each request it forwards. t must accept
// more than one Connect, as [Server.InMemory] and the client package's
// HTTP transport do. The front request's headers are not forwarded; use
// [ProxyURL] for that.
func ProxyTransport(t mcp.Transport) ProxyTarget {
	return ProxyTarget{open: func(context.Context, *backendSession) mcp.Transport { return t }}
}

// A ProxyOption configures the provider [NewProxyProvider] returns.
type ProxyOption func(*ProxyProvider)

// defaultProxyCacheTTL is how long a proxy uses the backend's lists to
// find the component a request names, as Python FastMCP's default
// cache_ttl.
const defaultProxyCacheTTL = 5 * time.Minute

// WithProxyCacheTTL sets how long the proxy uses the backend's lists to
// find the component a call, read, or get names, instead of listing again.
// The default is 5 minutes, and 0 turns the cache off, which suits a
// backend whose lists change often.
func WithProxyCacheTTL(ttl time.Duration) ProxyOption {
	return func(p *ProxyProvider) { p.ttl = ttl }
}

// NewProxyProvider returns a provider that serves the tools, resources,
// resource templates, and prompts of the backend at target, as Python
// FastMCP's ProxyProvider does. Add it to a server with
// [Server.AddProvider], with [WithNamespace] to keep its names apart.
// [NewProxy] builds a server around one.
//
// Lists always come from the backend. To find the component a call,
// read, or get names, the provider uses the backend's last lists for the
// time [WithProxyCacheTTL] sets. The backend must speak protocol version
// 2026-07-28.
//
// A call passes the backend's result through: a tool error stays a tool
// error, and a request for input goes to the client. The backend's
// requestState goes to the client inside a state the front server seals
// for the call and its caller, as Python FastMCP's front server seals
// it, and the backend gets back exactly the state it sent; a state the
// front server did not seal for that call and caller is refused.
//
// Errors follow Python FastMCP's server: a JSON-RPC error from the
// backend on a read or a prompt passes through with its code and
// message, and on a call it becomes a tool error that the front server
// masks as [WithMaskErrorDetails] says, except the missing-capability
// error, whose code the protocol requires. A proxy's tools do not run as
// background tasks.
func NewProxyProvider(target ProxyTarget, opts ...ProxyOption) *ProxyProvider {
	p := &ProxyProvider{target: target, ttl: defaultProxyCacheTTL}
	for _, o := range opts {
		o(p)
	}
	return p
}

// NewProxy returns a server named name that serves the backend at target
// through a [ProxyProvider], as Python FastMCP's create_proxy does. When
// opts set no instructions, server/discover reports the backend's.
func NewProxy(name string, target ProxyTarget, opts ...ServerOption) *Server {
	s := New(name, opts...)
	p := NewProxyProvider(target)
	s.AddProvider(p)
	s.AddMiddleware(proxyInstructions{provider: p})
	return s
}

// proxyInstructions fills in the backend's instructions on
// server/discover when the proxy has none of its own, as Python FastMCP's
// ProxyMetadataMiddleware does.
type proxyInstructions struct {
	BaseMiddleware
	provider *ProxyProvider
}

func (m proxyInstructions) OnDiscover(ctx context.Context, req *DiscoverRequest, next CallNext[*DiscoverRequest, *mcp.DiscoverResult]) (*mcp.DiscoverResult, error) {
	res, err := next(ctx, req)
	if err != nil || res.Instructions != "" {
		return res, err
	}
	out := *res
	out.Instructions = m.provider.instructions(ctx)
	return &out, nil
}

// proxyDiscoverWait bounds how long discovery waits for the backend, so a
// slow or hung backend does not hold every client's discovery.
const proxyDiscoverWait = 5 * time.Second

// instructions returns the backend's instructions, or "" when the backend
// does not answer within proxyDiscoverWait. A backend that cannot be
// reached leaves the proxy's own result, as in Python, so discovery does
// not fail with it. A program that discovery starts runs on when
// discovery stops waiting, for the requests that follow.
func (p *ProxyProvider) instructions(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, proxyDiscoverWait)
	defer cancel()
	if p.target.shared {
		b, err := p.sharedSession(ctx, true)
		if err != nil {
			return ""
		}
		return b.cs.InitializeResult().Instructions
	}
	b, err := connectBackend(ctx, p.target)
	if err != nil {
		return ""
	}
	defer func() { _ = b.cs.Close() }()
	return b.cs.InitializeResult().Instructions
}

// reservedHeader reports whether name is a header the MCP transport sets.
func reservedHeader(name string) bool {
	name = http.CanonicalHeaderKey(name)
	return name == "Accept" || name == "Content-Type" || strings.HasPrefix(name, "Mcp-")
}

// originOf returns the scheme and host of rawURL, or "" when it has none.
func originOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}
