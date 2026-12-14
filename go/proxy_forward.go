package fastmcp

import (
	"context"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectionMetaKeys are the _meta keys that describe one MCP connection.
// They never cross the proxy: the backend connection stamps its own, as
// Python FastMCP's proxy drops them.
var connectionMetaKeys = []string{mcp.MetaKeyProtocolVersion, mcp.MetaKeyClientInfo, mcp.MetaKeyClientCapabilities}

// relayedCapabilities are the client capabilities a backend may ask the
// front client to use through a request for input. The proxy declares to
// the backend those the front client declared, and no extension, as
// Python FastMCP's proxy mirrors the front client's.
var relayedCapabilities = []string{"elicitation", "sampling", "roots"}

// proxyMeta returns the _meta of a backend request made for the front
// request in ctx: the front request's own, which carries its log level,
// trace context, and anything else the client added, without the
// connection's keys and the progress token, plus the front client's
// relayed capabilities and token, the proxy's progress token, when the
// client asked for progress.
func proxyMeta(ctx context.Context, token string) mcp.Meta {
	meta := mcp.Meta(RequestMeta(ctx))
	if meta == nil {
		meta = mcp.Meta{}
	}
	declared, _ := meta[mcp.MetaKeyClientCapabilities].(map[string]any)
	for _, key := range connectionMetaKeys {
		delete(meta, key)
	}
	delete(meta, "progressToken")
	caps := map[string]any{}
	for _, name := range relayedCapabilities {
		if value, ok := declared[name]; ok {
			caps[name] = value
		}
	}
	meta[mcp.MetaKeyClientCapabilities] = caps
	if token != "" {
		meta["progressToken"] = token
	}
	return meta
}

// resultMeta returns the _meta of a backend result that the proxy passes
// on: the backend's, without the connection's keys and the backend's
// server info, so the client sees the proxy's identity, as Python
// FastMCP's default "proxy" identity.
func resultMeta(meta mcp.Meta) mcp.Meta {
	out := maps.Clone(meta)
	for _, key := range connectionMetaKeys {
		delete(out, key)
	}
	delete(out, mcp.MetaKeyServerInfo)
	if len(out) == 0 {
		return nil
	}
	return out
}

// unforwardedHeaders are the headers of a front request that a backend
// connection never carries, by canonical name: those [Headers] withholds,
// less Authorization, which forwardableHeaders decides on, plus
// Last-Event-ID. Mcp- headers are left out by prefix.
var unforwardedHeaders = func() map[string]bool {
	out := map[string]bool{"Last-Event-Id": true}
	// The package's init adds the credential headers to withheldHeaders
	// after this runs, so they are added here too.
	for name := range withheldHeaders {
		out[name] = true
	}
	for _, name := range credentialHeaders {
		out[name] = true
	}
	delete(out, "Authorization")
	return out
}()

// forwardableHeaders returns the headers of the front request in ctx that
// a backend connection carries, as Python FastMCP's proxy chooses them:
// every header but those that describe one HTTP hop or one MCP
// connection, and Authorization only when the server verified no token
// for the request.
func forwardableHeaders(ctx context.Context) http.Header {
	header := AllHeaders(ctx)
	_, verified := AccessToken(ctx)
	for name := range header {
		if unforwardedHeaders[name] || strings.HasPrefix(name, "Mcp-") || verified && name == "Authorization" {
			delete(header, name)
		}
	}
	return header
}

// withBackendHeaders returns a copy of base, or of [http.DefaultClient]
// when base is nil, whose requests to origin carry headers.
func withBackendHeaders(base *http.Client, origin string, headers http.Header) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	c := *base
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.Transport = limitedBodies{next: backendHeaders{next: next, origin: origin, headers: headers}}
	return &c
}

// maxBackendMessage bounds one message from a URL backend, as Python
// FastMCP bounds an event of its HTTP client's streams, so a backend
// cannot make the proxy hold a response of any size.
const maxBackendMessage = 1 << 20

// errBackendMessageTooLarge is the error of a backend message larger than
// maxBackendMessage.
var errBackendMessageTooLarge = fmt.Errorf("fastmcp: the proxy's backend sent a message larger than %d bytes", maxBackendMessage)

// limitedBodies bounds the body of every response, which go-sdk reads
// whole: a JSON result, and an error response of any type. go-sdk reads a
// successful event stream one event at a time, which MaxEventSize
// bounds, and the stream as a whole may run as long as the call.
type limitedBodies struct{ next http.RoundTripper }

func (t limitedBodies) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode/100 != 2 || mediaType != "text/event-stream" {
		res.Body = &limitedBody{ReadCloser: res.Body, left: maxBackendMessage}
	}
	return res, nil
}

// limitedBody fails a read that goes past left bytes.
type limitedBody struct {
	io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	// Reading one byte past the limit tells a body of exactly the limit
	// from a longer one.
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return n, errBackendMessageTooLarge
	}
	return n, err
}

// backendHeaders sets headers on each request it sends to origin. The
// http.Client takes the Authorization header off a redirect to another
// host, but a transport below it sees the redirected request and would
// add the header again.
type backendHeaders struct {
	next    http.RoundTripper
	origin  string
	headers http.Header
}

// RoundTrip sends a copy of req, because a RoundTripper must not change
// the request it is given.
func (t backendHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	if originOf(req.URL.String()) != t.origin {
		return t.next.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	for name, values := range t.headers {
		req.Header[name] = values
	}
	return t.next.RoundTrip(req)
}

// A listCache holds one of a backend's lists and when it was read. A
// read records a generation when it starts and stores its list only if
// no read started after it, so a slow read never replaces a newer list.
type listCache[T any] struct {
	mu         sync.Mutex
	items      []*T
	at         time.Time
	valid      bool
	generation uint64
}

// get returns copies of the cached items when they are younger than ttl.
func (c *listCache[T]) get(ttl time.Duration) ([]*T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.valid || time.Since(c.at) >= ttl {
		return nil, false
	}
	return c.copies(c.items), true
}

// begin starts a read and returns its generation and the previous list.
// The previous list is read-only, even after expiry.
func (c *listCache[T]) begin() (uint64, []*T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	return c.generation, c.items
}

// invalidate drops the cached items, and keeps a read that began before
// from storing its older list.
func (c *listCache[T]) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid = false
	c.generation++
}

// put stores the items of the read that began as generation, unless
// another began since.
func (c *listCache[T]) put(generation uint64, items []*T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}
	c.items, c.at, c.valid = items, time.Now(), true
}

// copies returns a copy of each item, so that a caller that changes an
// item, as a namespace does, changes neither the cache nor another
// request's list.
func (*listCache[T]) copies(items []*T) []*T {
	out := make([]*T, len(items))
	for i, item := range items {
		out[i] = shallowCopy(item)
	}
	return out
}
