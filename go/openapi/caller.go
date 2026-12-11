package openapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A caller sends a provider's requests to the API.
type caller struct {
	base        string
	client      *http.Client
	timeout     time.Duration
	maxResponse int64
	forward     bool
	forwardOnly []string
}

func newCaller(cfg config, base string) caller {
	client := &http.Client{}
	userPolicy := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if cfg.client != nil {
		*client = *cfg.client
		userPolicy = cfg.client.CheckRedirect
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origin(req.URL) != origin(via[0].URL) {
			return http.ErrUseLastResponse
		}
		if userPolicy == nil {
			return defaultRedirectPolicy(via)
		}
		return userPolicy(req, via)
	}
	return caller{
		base:        base,
		client:      client,
		timeout:     cfg.timeout,
		maxResponse: cfg.maxResponse,
		forward:     cfg.forward,
		forwardOnly: cfg.forwardOnly,
	}
}

// defaultRedirectPolicy is net/http's: stop after 10 redirects.
func defaultRedirectPolicy(via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// origin returns the scheme and host of u, which a redirect must keep.
func origin(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if u.Scheme == "https" && u.Port() == "443" || u.Scheme == "http" && u.Port() == "80" {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	return u.Scheme + "://" + host
}

// An apiResponse is a successful response from the API.
type apiResponse struct {
	header http.Header
	body   []byte
}

// A statusError is a response whose status is not 2xx.
type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string { return e.message }

// errTimeout is the error of a request that ran out of time.
var errTimeout = errors.New("Upstream request timed out, please retry") //nolint:staticcheck // Python FastMCP's exact message, which clients see

// errRateLimited is the error of a 429 response.
var errRateLimited = errors.New("Rate limited by upstream API, please retry later") //nolint:staticcheck // as above

// A transportError is a request that got no response. Its cause can name
// hosts and addresses inside the network, so clients do not see it.
type transportError struct{ err error }

func (e *transportError) Error() string { return "the request to the API failed" }

func (e *transportError) Unwrap() error { return e.err }

// errTooLarge is the error of a response larger than the bound.
type tooLargeError struct{ limit int64 }

func (e *tooLargeError) Error() string {
	return fmt.Sprintf("the API's response is larger than %d bytes", e.limit)
}

// send builds the request for a route's call, sends it, and returns the
// response when it succeeded.
func (c caller) send(ctx context.Context, r *route, args *object) (*apiResponse, error) {
	built, err := build(r, c.base, args)
	if err != nil {
		return nil, fmt.Errorf("Error building request for %s %s: %w", r.Method, r.Path, err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := c.request(ctx, built)
	if err != nil {
		return nil, fmt.Errorf("Error building request for %s %s: %w", r.Method, r.Path, err)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, c.failure(ctx, err)
	}
	defer res.Body.Close() //nolint:errcheck // a read error matters, a close error does not
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, errRateLimited
	}
	var reader io.Reader = res.Body
	if !res.Uncompressed && strings.EqualFold(res.Header.Get("Content-Encoding"), "gzip") {
		compressed, gzipErr := gzip.NewReader(res.Body)
		if gzipErr != nil {
			return nil, c.failure(ctx, gzipErr)
		}
		defer compressed.Close() //nolint:errcheck // reading reports corruption; closing frees resources
		reader = compressed
	}
	body, err := io.ReadAll(io.LimitReader(reader, min(c.maxResponse, math.MaxInt64-1)+1))
	if err != nil {
		return nil, c.failure(ctx, err)
	}
	if int64(len(body)) > c.maxResponse {
		return nil, &tooLargeError{c.maxResponse}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, statusFailure(res, body)
	}
	return &apiResponse{header: res.Header, body: body}, nil
}

// failure classifies an error of sending a request or reading its
// response.
func (c caller) failure(ctx context.Context, err error) error {
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errTimeout
	}
	return &transportError{err}
}

// request turns a built request into an *http.Request, with the MCP
// request's headers that the provider forwards.
func (c caller) request(ctx context.Context, built *builtRequest) (*http.Request, error) {
	u := built.url
	if len(built.query) > 0 {
		var q []string
		for _, p := range built.query {
			q = append(q, url.QueryEscape(p.name)+"="+url.QueryEscape(p.value))
		}
		u += "?" + strings.Join(q, "&")
	}
	var body io.Reader
	if built.hasBody {
		body = bytes.NewReader(built.body)
	}
	req, err := http.NewRequestWithContext(ctx, built.method, u, body)
	if err != nil {
		return nil, err
	}
	for _, h := range built.headers {
		req.Header.Set(h[0], h[1])
	}
	if built.contentType != "" {
		req.Header.Set("Content-Type", built.contentType)
	}
	if len(built.cookies) > 0 {
		var pairs []string
		if header := req.Header.Get("Cookie"); header != "" {
			pairs = append(pairs, header)
		}
		for _, ck := range built.cookies {
			pairs = append(pairs, ck[0]+"="+ck[1])
		}
		req.Header.Set("Cookie", strings.Join(pairs, "; "))
	}
	c.forwardHeaders(ctx, req)
	return req, nil
}

// forwardHeaders sets the MCP request's headers that the request does not
// set: those fastmcp.Headers returns, which leaves out credentials and
// connection headers, except the Mcp- headers, which describe the MCP
// connection, and only the configured ones when there are any.
func (c caller) forwardHeaders(ctx context.Context, req *http.Request) {
	if !c.forward {
		return
	}
	for name, values := range fastmcp.Headers(ctx) {
		// The HTTP transport negotiates the encodings it can decompress.
		if _, set := req.Header[name]; set || name == "Accept-Encoding" || strings.HasPrefix(name, "Mcp-") {
			continue
		}
		if c.forwardOnly != nil && !containsFold(c.forwardOnly, name) {
			continue
		}
		req.Header[name] = values
	}
}

func containsFold(list []string, s string) bool {
	for _, item := range list {
		if strings.EqualFold(item, s) {
			return true
		}
	}
	return false
}

// maxErrorBody bounds the part of an error response's body that an error
// message repeats, in characters, as Python FastMCP bounds it.
const maxErrorBody = 1000

// statusFailure describes a response whose status is not 2xx, as Python
// FastMCP does: the status, a redirect's Location, and the body, as JSON
// when it is JSON, left out when it is HTML.
func statusFailure(res *http.Response, body []byte) error {
	reason := strings.TrimSpace(strings.TrimPrefix(res.Status, strconv.Itoa(res.StatusCode)))
	msg := fmt.Sprintf("HTTP error %d: %s", res.StatusCode, reason)
	if loc := res.Header.Get("Location"); loc != "" && res.StatusCode >= 300 && res.StatusCode < 400 {
		msg += " - Location: " + loc
	}
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	text := responseText(body, res.Header.Get("Content-Type"))
	if text != "" && mediaType != "text/html" && mediaType != "application/xhtml+xml" {
		if value, err := decode(body); err == nil {
			msg += " - " + boundErrorBody(pyDumps(value, false))
		} else if lower := strings.ToLower(strings.TrimLeft(text, " \t\r\n")); !strings.HasPrefix(lower, "<!doctype html") && !strings.HasPrefix(lower, "<html") {
			msg += " - " + boundErrorBody(text)
		}
	}
	return &statusError{code: res.StatusCode, message: msg}
}

func boundErrorBody(s string) string {
	runes := []rune(s)
	if len(runes) <= maxErrorBody {
		return s
	}
	return string(runes[:maxErrorBody]) + "… (truncated)"
}

// visibleError returns the message a client sees for a failed call: the
// rate limit and timeout messages always, as Python FastMCP sends them
// even when it masks errors; masked, the message naming the call; and
// otherwise the error, except a transport error's cause.
func visibleError(ctx context.Context, err error, masked string) string {
	if errors.Is(err, errRateLimited) || errors.Is(err, errTimeout) {
		return err.Error()
	}
	if te, ok := errors.AsType[*transportError](err); ok {
		slog.WarnContext(ctx, "fastmcp/openapi: a request to the API failed", "error", te.err)
	}
	if fastmcp.MasksErrorDetails(ctx) {
		return masked
	}
	return err.Error()
}

// toolError answers a failed tool call with a tool error result, or with
// the context's error when the caller went away.
func (c caller) toolError(ctx context.Context, name string, err error) (mcp.Result, bool, error) {
	if ctx.Err() != nil {
		return nil, true, ctx.Err()
	}
	text := visibleError(ctx, err, fmt.Sprintf("Error calling tool '%s'", name))
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, true, nil
}

// readError is the error of a failed resource read.
func (c caller) readError(ctx context.Context, uri string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fastmcp.Errorf("%s", visibleError(ctx, err, fmt.Sprintf("Error reading resource '%s'", uri)))
}
