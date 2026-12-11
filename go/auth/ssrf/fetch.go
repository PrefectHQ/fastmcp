package ssrf

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"time"
)

// Defaults match the keyword defaults of Python's ssrf_safe_fetch.
const (
	defaultMaxSize        = 5120
	defaultTimeout        = 10 * time.Second
	defaultOverallTimeout = 30 * time.Second
	// maxHeaderBytes caps the response headers, which MaxSize does not
	// cover, so a hostile server cannot make a fetch hold megabytes of
	// them. Real JWKS and metadata responses send a few hundred bytes.
	maxHeaderBytes = 64 << 10
)

// A Fetcher fetches https URLs that come from outside the server, such as a
// JWKS URI or a client metadata document URL, and refuses any whose host
// resolves to an address IsAllowed refuses. It connects only to the addresses
// it checked, so a second DNS answer cannot move the connection to a private
// address. It follows no redirects and uses no proxy unless
// FASTMCP_SSRF_TRUST_PROXY hands DNS and egress to one.
//
// The zero value uses the defaults of Python's ssrf_safe_fetch. A Fetcher is
// safe for concurrent use.
type Fetcher struct {
	// MaxSize caps the response body in bytes. Zero or less means 5120. The
	// response headers have a cap of their own, 64 KiB.
	MaxSize int64
	// Timeout bounds each connect, TLS handshake, read, and write. Zero or
	// less means 10 seconds.
	Timeout time.Duration
	// OverallTimeout bounds the whole fetch, DNS included. Zero or less
	// means 30 seconds.
	OverallTimeout time.Duration
	// RequirePath refuses a URL whose path is empty or "/", as a client ID
	// metadata document URL must have a path.
	RequirePath bool
	// Admit, when set, is called before each connection the fetch makes,
	// with the checked address it is about to dial. An error refuses the
	// connection and ends the fetch with an error that wraps ErrFetch and
	// Admit's error. The release func it returns, which may be nil, runs
	// once, when that connection closes or fails to open, and at the
	// latest when the fetch returns.
	//
	// It lets a caller limit the connections to one address. It sees the
	// addresses the fetch dials, not ones a lookup of its own would find,
	// which a host's DNS could answer differently. It is not called in
	// proxy-trust mode, where the proxy resolves the host.
	Admit func(addr netip.Addr) (release func(), err error)

	// Tests in this package set these to fetch from a local TLS server.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	allow   func(netip.Addr) bool
	rootCAs *x509.CertPool
	getenv  func(string) string
	// dial, when set, connects in place of the dialer's DialContext, so a
	// test can fail one address without relying on how the host's network
	// answers.
	dial func(ctx context.Context, d *net.Dialer, network, address string) (net.Conn, error)
}

// A Response is a response that FetchResponse accepted.
type Response struct {
	// Body is the whole response body, at most MaxSize bytes.
	Body []byte
	// StatusCode is one of the statuses FetchResponse was asked to accept.
	StatusCode int
	// Header holds the response headers.
	Header http.Header
}

// errOverallTimeout is the cause FetchResponse gives its context, so it can
// tell its own deadline from one the caller set.
var errOverallTimeout = errors.New("ssrf: overall timeout")

// Fetch sends a GET to rawURL and returns the body of a 200 response. Every
// error wraps ErrUnsafeURL or ErrFetch.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) ([]byte, error) {
	resp, err := f.FetchResponse(ctx, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// FetchResponse sends a GET to rawURL with the headers in header and returns
// the response if its status is one of statuses, or 200 when statuses is
// empty. A Host header in header is ignored: the request goes to the URL's
// host. Every error wraps ErrUnsafeURL or ErrFetch.
func (f *Fetcher) FetchResponse(ctx context.Context, rawURL string, header http.Header, statuses ...int) (*Response, error) {
	if len(statuses) == 0 {
		statuses = []int{http.StatusOK}
	}
	ctx, cancel := context.WithTimeoutCause(ctx, f.overallTimeout(), errOverallTimeout)
	defer cancel()
	resp, err := f.fetch(ctx, rawURL, header, statuses)
	if err != nil && ctx.Err() != nil {
		// Whatever step was running when the context ended reports the
		// context, not its own failure.
		cause := context.Cause(ctx)
		if errors.Is(cause, errOverallTimeout) {
			return nil, fetchFailed("Overall timeout exceeded: "+rawURL, nil)
		}
		return nil, fetchFailed(fmt.Sprintf("Error fetching %s: %v", rawURL, cause), cause)
	}
	return resp, err
}

func (f *Fetcher) fetch(ctx context.Context, rawURL string, header http.Header, statuses []int) (*Response, error) {
	t, err := f.target(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	req := (&http.Request{
		Method: http.MethodGet,
		URL:    t.url,
		Host:   t.url.Host,
		Header: make(http.Header, len(header)),
	}).WithContext(ctx)
	for k, v := range header {
		if http.CanonicalHeaderKey(k) != "Host" {
			req.Header[k] = slices.Clone(v)
		}
	}

	// The transport closes a connection on its own after the response,
	// but not before the fetch returns; closing them here runs every
	// Admit release by then.
	var conns openConns
	defer conns.closeAll()
	transports := f.transports(t, &conns)
	var lastErr error
	for _, tr := range transports {
		resp, err := f.attempt(tr, req, rawURL, statuses)
		if err == nil || errors.Is(err, ErrUnsafeURL) || errors.Is(err, ErrFetch) {
			// A refusal at the dial arrives inside the client's *url.Error,
			// whose message adds the request line to the refusal's own.
			if refusal, ok := errors.AsType[*ssrfError](err); ok {
				return nil, refusal
			}
			return resp, err
		}
		// A connection or protocol error moves on to the next address, as
		// Python does.
		lastErr = err
	}
	if ne, ok := errors.AsType[net.Error](lastErr); ok && ne.Timeout() {
		return nil, fetchFailed("Timeout fetching "+rawURL, lastErr)
	}
	return nil, fetchFailed(fmt.Sprintf("Error fetching %s: %v", rawURL, lastErr), lastErr)
}

// transports returns one transport per connection attempt: one per checked
// address, or one through the proxy in proxy-trust mode. None reads proxy
// settings from the environment, keeps connections, or speaks HTTP/2, which
// httpx does not either by default.
func (f *Fetcher) transports(t *target, conns *openConns) []*http.Transport {
	base := func() *http.Transport {
		return &http.Transport{
			TLSClientConfig:        &tls.Config{RootCAs: f.rootCAs, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    f.timeout(),
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: maxHeaderBytes,
		}
	}
	if t.proxy != nil {
		tr := base()
		tr.Proxy = http.ProxyURL(t.proxy)
		tr.DialContext = f.dialProxy
		return []*http.Transport{tr}
	}
	out := make([]*http.Transport, len(t.addrs))
	for i, a := range t.addrs {
		out[i] = base()
		out[i].DialContext = f.dialAddr(netip.AddrPortFrom(a, t.port), conns)
	}
	return out
}

// attempt sends req through tr. An error wrapping ErrFetch ends the fetch;
// any other error lets the caller try the next address.
func (f *Fetcher) attempt(tr *http.Transport, req *http.Request, rawURL string, statuses []int) (*Response, error) {
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if !slices.Contains(statuses, resp.StatusCode) {
		return nil, fetchFailed(fmt.Sprintf("HTTP %d fetching %s", resp.StatusCode, rawURL), nil)
	}
	limit := f.maxSize()
	if resp.ContentLength > limit {
		return nil, fetchFailed(fmt.Sprintf("Response too large: %d bytes (max %d)", resp.ContentLength, limit), nil)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fetchFailed(fmt.Sprintf("Response too large: exceeded %d bytes", limit), nil)
	}
	return &Response{Body: body, StatusCode: resp.StatusCode, Header: resp.Header}, nil
}

func (f *Fetcher) allowed(ip netip.Addr) bool {
	if f.allow != nil {
		return f.allow(ip)
	}
	return IsAllowed(ip)
}

func (f *Fetcher) maxSize() int64 {
	if f.MaxSize > 0 {
		return f.MaxSize
	}
	return defaultMaxSize
}

func (f *Fetcher) timeout() time.Duration {
	if f.Timeout > 0 {
		return f.Timeout
	}
	return defaultTimeout
}

func (f *Fetcher) overallTimeout() time.Duration {
	if f.OverallTimeout > 0 {
		return f.OverallTimeout
	}
	return defaultOverallTimeout
}
