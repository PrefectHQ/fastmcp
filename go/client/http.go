package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrReservedHeader is wrapped by the error [Connect] returns when
// [WithHeader] names a header that the protocol and the SDK set.
var ErrReservedHeader = errors.New("the header is one the MCP transport sets")

// HTTP returns a transport that connects to a Streamable HTTP endpoint,
// such as "http://127.0.0.1:8000/mcp". When an option is invalid, the
// transport's Connect, and so [Connect], returns the error.
func HTTP(endpoint string, opts ...HTTPOption) mcp.Transport {
	cfg := httpConfig{transport: mcp.StreamableClientTransport{Endpoint: endpoint}, headers: http.Header{}}
	for _, o := range opts {
		o(&cfg)
	}
	t := cfg.transport
	if len(cfg.headers) > 0 {
		t.HTTPClient = withHeaders(t.HTTPClient, originOf(endpoint), cfg.headers)
	}
	return &httpTransport{sdk: t, err: cfg.err}
}

// httpTransport is the transport [HTTP] returns: the SDK's, or the error
// of an invalid option.
type httpTransport struct {
	sdk mcp.StreamableClientTransport
	err error
}

func (t *httpTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	if t.err != nil {
		return nil, t.err
	}
	return t.sdk.Connect(ctx)
}

// An HTTPOption configures the transport [HTTP] returns.
type HTTPOption func(*httpConfig)

// httpConfig collects the options of [HTTP]. The headers are kept apart
// from the transport so that [WithHTTPClient] and [WithHeader] give the same
// result in either order.
type httpConfig struct {
	transport mcp.StreamableClientTransport
	headers   http.Header
	// err is the first invalid option's error.
	err error
}

// WithHTTPClient sets the HTTP client that sends requests, for TLS
// settings or timeouts. The default is [http.DefaultClient]. Headers from
// [WithHeader] and [WithBearerToken] are added to its requests; the
// client itself is not changed.
func WithHTTPClient(c *http.Client) HTTPOption {
	return func(cfg *httpConfig) { cfg.transport.HTTPClient = c }
}

// WithHeader sends a header with every request to the server, replacing
// any value the request already has for name. It sends the header only to
// the origin of the URL given to [HTTP], so a redirect to another origin
// does not carry it. It refuses the headers the protocol and the SDK set,
// including Accept, Content-Type, Last-Event-ID, and every name that
// starts with Mcp-. Connect then returns an error that wraps [ErrReservedHeader].
func WithHeader(name, value string) HTTPOption {
	return func(cfg *httpConfig) {
		if !reserved(name) {
			cfg.headers.Set(name, value)
			return
		}
		if cfg.err == nil {
			cfg.err = fmt.Errorf("client: WithHeader(%q): %w", name, ErrReservedHeader)
		}
	}
}

// reserved reports whether name is a header the SDK sets for the protocol.
func reserved(name string) bool {
	name = http.CanonicalHeaderKey(name)
	return name == "Accept" || name == "Content-Type" || name == "Last-Event-Id" || strings.HasPrefix(name, "Mcp-")
}

// WithBearerToken sends "Authorization: Bearer token" with every request
// to the server's origin, and never to another origin a redirect leads to.
// Use [WithOAuth] for a token that expires or is obtained
// by a flow.
func WithBearerToken(token string) HTTPOption {
	return WithHeader("Authorization", "Bearer "+token)
}

// WithOAuth passes handler to the SDK's transport, which asks it for a
// token source on each request and calls it to authorize when the server
// answers 401 or 403. The handler comes from the SDK's auth package; this
// package does not run an OAuth flow itself. Do not combine it with
// [WithBearerToken], since both set the Authorization header.
func WithOAuth(handler auth.OAuthHandler) HTTPOption {
	return func(cfg *httpConfig) { cfg.transport.OAuthHandler = handler }
}

// WithTransport changes any other field of the SDK's transport, such as
// MaxRetries or DisableStandaloneSSE.
func WithTransport(change func(*mcp.StreamableClientTransport)) HTTPOption {
	return func(cfg *httpConfig) { change(&cfg.transport) }
}

// withHeaders returns a copy of base, or of [http.DefaultClient] when base
// is nil, whose requests carry headers. The copy leaves the caller's
// client alone.
func withHeaders(base *http.Client, origin string, headers http.Header) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	c := *base
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.Transport = headerTransport{next: next, origin: origin, headers: headers}
	return &c
}

// originOf returns the scheme and host of rawURL, or "" when it has none.
func originOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// headerTransport sets headers on each request it sends to origin. The
// http.Client takes the Authorization header off a redirect to another
// host, but a transport below it sees the redirected request and would add
// the header again.
type headerTransport struct {
	next    http.RoundTripper
	origin  string
	headers http.Header
}

// RoundTrip sends a copy of req, because a RoundTripper must not change
// the request it is given.
func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if originOf(req.URL.String()) != t.origin {
		return t.next.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	for name, values := range t.headers {
		req.Header[name] = values
	}
	return t.next.RoundTrip(req)
}
