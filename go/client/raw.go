package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// go-sdk's client decodes each result into its own type, which drops what
// it has no field for, such as the task in a task result, and it refuses a
// notification it has no handler for, such as notifications/events/event.
// So the client reads the messages of its own requests below the SDK, at
// the transport, and still lets the SDK send every request itself:
//
//   - Over stdio and in memory, a tapConn wraps the SDK's mcp.Connection.
//     Those connections are go-sdk's ioConn, which takes no session state
//     from the SDK through an unexported method, so a wrapper loses
//     nothing. tapConn learns each request's ID when the SDK writes it, and
//     reads the response and the notifications/events/* that carry the ID
//     as their subscription ID.
//   - Over Streamable HTTP, a tapRoundTripper wraps the SDK transport's HTTP
//     client. The SDK's connection there takes session state through an
//     unexported method, so it cannot be wrapped. Each POST carries one
//     request, so everything in its response body is that request's.
//
// A request opts in with a rawCall in its context, which reaches the
// transport because the SDK writes each request with its caller's context.

// eventsNotificationPrefix is the method prefix of the notifications an
// events/stream request receives.
const eventsNotificationPrefix = "notifications/events/"

// subscriptionIDMetaKey is the _meta key whose value names the events/stream
// request a notification belongs to: the request's JSON-RPC ID.
const subscriptionIDMetaKey = "io.modelcontextprotocol/subscriptionId"

// A rawCall is one request whose raw messages the client reads below the
// SDK. A request that the SDK retries for input-required results is one
// rawCall over several JSON-RPC requests.
type rawCall struct {
	// header holds headers to send with the request over HTTP, such as
	// Mcp-Name for a method the SDK does not name.
	header http.Header
	// onNotification, when set, receives the notifications/events/* of the
	// request, in the order the server sent them.
	onNotification func(method string, params json.RawMessage)
	// round bounds the wait for each response, not counting the time
	// between rounds; zero means no bound. When it passes, expire runs.
	round  time.Duration
	expire func()

	mu     sync.Mutex
	result json.RawMessage
	timer  *time.Timer
}

type rawCallKey struct{}

// withRawCall returns ctx carrying call, for the transport to find.
func withRawCall(ctx context.Context, call *rawCall) context.Context {
	return context.WithValue(ctx, rawCallKey{}, call)
}

func rawCallFrom(ctx context.Context) *rawCall {
	call, _ := ctx.Value(rawCallKey{}).(*rawCall)
	return call
}

// sent starts the bound on the response to a request just written. A
// request written again, as go-sdk does over HTTP after it authorizes,
// restarts the bound.
func (c *rawCall) sent() {
	if c.round <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(c.round, c.expire)
}

// answered records the result of the request's latest response, and stops
// its bound.
func (c *rawCall) answered(result json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.result = result
	if c.timer != nil {
		c.timer.Stop()
	}
}

// lastResult returns the raw result of the latest response, or nil when
// none has arrived or it was an error.
func (c *rawCall) lastResult() json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result
}

// notified passes on a notifications/events/* message of the request.
func (c *rawCall) notified(method string, params json.RawMessage) {
	if c.onNotification != nil {
		c.onNotification(method, params)
	}
}

// tapTransport returns target with the client's tap under it, and reports
// whether it could put one there: on go-sdk's stdio, pipe, and in-memory
// transports, on this package's [HTTP], on a go-sdk Streamable HTTP
// transport, and on a server's [fastmcp.Server.InMemory]. Any other
// transport is returned as it is.
func tapTransport(target mcp.Transport) (mcp.Transport, bool) {
	switch t := target.(type) {
	case *httpTransport:
		tapped := *t
		tapped.sdk.HTTPClient = tapHTTPClient(t.sdk.HTTPClient)
		return &tapped, true
	case *mcp.StreamableClientTransport:
		tapped := *t
		tapped.HTTPClient = tapHTTPClient(t.HTTPClient)
		return &tapped, true
	case *mcp.CommandTransport, *mcp.IOTransport, *mcp.StdioTransport, *mcp.InMemoryTransport, *fastmcp.InMemoryTransport:
		return ioTap{t}, true
	default:
		return target, false
	}
}

// ioTap is a transport whose connections are go-sdk's ioConn, wrapped in a
// tapConn.
type ioTap struct{ mcp.Transport }

func (t ioTap) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &tapConn{Connection: conn, calls: map[string]tappedCall{}}, nil
}

// tapConn reads the messages of rawCalls on a stdio or in-memory
// connection. It finds them by request ID, which the SDK chooses when it
// writes the request.
type tapConn struct {
	mcp.Connection

	mu    sync.Mutex
	calls map[string]tappedCall
}

// A tappedCall is a request ID's rawCall, and the function that stops
// watching the request's context.
type tappedCall struct {
	call *rawCall
	stop func() bool
}

// Write notes the ID of a request whose context has a rawCall before it
// writes it, so the response cannot arrive first. The note goes when the
// response arrives, or when the request's context ends: go-sdk's server
// sends no response to a request the client cancelled.
func (c *tapConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() {
		if call := rawCallFrom(ctx); call != nil {
			key := idKey(req.ID)
			c.mu.Lock()
			c.calls[key] = tappedCall{call, context.AfterFunc(ctx, func() { c.take(key) })}
			c.mu.Unlock()
			call.sent()
		}
	}
	return c.Connection.Write(ctx, msg)
}

// Read returns the next message for the SDK. It hands a response to its
// rawCall as well, and hands notifications/events/* to theirs instead,
// since the SDK would refuse them.
func (c *tapConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := c.Connection.Read(ctx)
		if err != nil {
			return nil, err
		}
		switch m := msg.(type) {
		case *jsonrpc.Response:
			if call := c.take(idKey(m.ID)); call != nil {
				call.answered(m.Result)
			}
		case *jsonrpc.Request:
			if strings.HasPrefix(m.Method, eventsNotificationPrefix) {
				if call := c.subscriber(m.Params); call != nil {
					call.notified(m.Method, m.Params)
				}
				continue
			}
		}
		return msg, nil
	}
}

// take removes the note of the request with key, and returns its rawCall,
// or nil when there is none.
func (c *tapConn) take(key string) *rawCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	tapped, ok := c.calls[key]
	if !ok {
		return nil
	}
	delete(c.calls, key)
	tapped.stop()
	return tapped.call
}

// subscriber returns the rawCall whose request ID is the subscription ID
// in params' _meta, or nil when there is none.
func (c *tapConn) subscriber(params json.RawMessage) *rawCall {
	var frame struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(params, &frame) != nil {
		return nil
	}
	id, ok := frame.Meta[subscriptionIDMetaKey]
	if !ok {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[string(id)].call
}

// idKey returns the JSON encoding of id, which is also how a subscription
// ID that names it is written.
func idKey(id jsonrpc.ID) string {
	// An ID holds an int64 or a string, which always encode.
	b, _ := json.Marshal(id.Raw())
	return string(b)
}

// tapHTTPClient returns a copy of base, or of [http.DefaultClient] when
// base is nil, whose transport reads the responses of rawCalls.
func tapHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	c := *base
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.Transport = tapRoundTripper{next}
	return &c
}

// tapRoundTripper reads the response of each POST whose request has a
// rawCall in its context, as the SDK reads it.
type tapRoundTripper struct{ next http.RoundTripper }

func (t tapRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	call := rawCallFrom(req.Context())
	// go-sdk sends a call's notifications/cancelled with the call's
	// context, which is no part of the call: it carries none of the
	// call's headers, and its response holds nothing to read.
	notification := strings.HasPrefix(req.Header.Get("Mcp-Method"), "notifications/")
	if call == nil || req.Method != http.MethodPost || notification {
		return t.next.RoundTrip(req)
	}
	if len(call.header) > 0 {
		req = req.Clone(req.Context())
		for name, values := range call.header {
			req.Header[name] = values
		}
	}
	call.sent()
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch mediaType {
	case "text/event-stream":
		resp.Body = &sseReader{body: resp.Body, call: call}
	case "application/json":
		resp.Body = &jsonReader{body: resp.Body, call: call}
	}
	return resp, nil
}

// readMessage hands one JSON-RPC message from a response body to call: a
// response's result, or a notifications/events/* message. The SDK reads
// the same message and reports one that does not decode.
func readMessage(call *rawCall, data []byte) {
	msg, err := jsonrpc.DecodeMessage(data)
	if err != nil {
		return
	}
	switch m := msg.(type) {
	case *jsonrpc.Response:
		call.answered(m.Result)
	case *jsonrpc.Request:
		if strings.HasPrefix(m.Method, eventsNotificationPrefix) {
			call.notified(m.Method, m.Params)
		}
	}
}

// jsonReader reads a response body that is one JSON-RPC message, and
// hands it to its rawCall at the end.
type jsonReader struct {
	body io.ReadCloser
	call *rawCall
	buf  bytes.Buffer
}

func (r *jsonReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.buf.Write(p[:n])
	if errors.Is(err, io.EOF) {
		readMessage(r.call, r.buf.Bytes())
	}
	return n, err
}

func (r *jsonReader) Close() error { return r.body.Close() }

// sseReader reads a response body that is an SSE stream, and hands the
// data of each event to its rawCall as the SDK reads past the event.
type sseReader struct {
	body io.ReadCloser
	call *rawCall
	// line holds a line not yet ended; event and data, the event name and
	// the data lines of the event so far.
	line  []byte
	event string
	data  [][]byte
}

func (r *sseReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.scan(p[:n])
	if errors.Is(err, io.EOF) {
		// go-sdk ends the last event at the end of the body, with or
		// without the blank line after it.
		r.scan([]byte("\n\n"))
	}
	return n, err
}

func (r *sseReader) Close() error { return r.body.Close() }

// scan splits b into lines, and ends an event at each blank line, as the
// SSE format does. It reads the fields as go-sdk's parser does, and like
// go-sdk it reads only events named message, which an event without a
// name is.
func (r *sseReader) scan(b []byte) {
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			r.line = append(r.line, b...)
			return
		}
		line := bytes.TrimRight(append(r.line, b[:i]...), "\r")
		r.line = nil
		b = b[i+1:]
		if len(line) == 0 {
			if r.data != nil && (r.event == "" || r.event == "message") {
				readMessage(r.call, bytes.Join(r.data, []byte("\n")))
			}
			r.event, r.data = "", nil
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			r.event = string(value)
		case "data":
			r.data = append(r.data, bytes.Clone(value))
		}
	}
}
