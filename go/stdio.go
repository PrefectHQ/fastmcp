package fastmcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// stdioCalls holds back the end of standard input until the server has
// answered every request it read before the end.
//
// The SDK's JSON-RPC connection stops writing as soon as its reader returns
// an error: at io.EOF it cancels the requests still in flight and refuses to
// write their responses. A client that writes a request and then closes its
// end, as `echo request | server` does, would get no reply. So the reader
// that stdioCalls wraps returns io.EOF only once every call it passed on has
// a response written, has been cancelled by the client, or the connection
// has closed.
//
// Requests are counted from the bytes on their way to the SDK, not in a
// middleware, because a request the SDK has read but not yet dispatched is
// invisible to middleware, and a handler returns before its response is
// written.
type stdioCalls struct {
	mu      sync.Mutex
	changed sync.Cond
	pending map[jsonrpc.ID]bool
	closed  bool
}

func newStdioCalls() *stdioCalls {
	c := &stdioCalls{pending: map[jsonrpc.ID]bool{}}
	c.changed.L = &c.mu
	return c
}

// transport returns the SDK transport for r and w, with the end of r held
// back as described on stdioCalls, and the writer under it, which pushes
// from the connection's requests write through.
func (c *stdioCalls) transport(r io.ReadCloser, w io.WriteCloser, pushTimeout time.Duration) (*mcp.IOTransport, *push.LineWriter) {
	lines := push.NewLineWriter(w, pushTimeout)
	return &mcp.IOTransport{Reader: &stdioReader{r: r, calls: c}, Writer: stdioWriter{lines, c}}, lines
}

// read records a message read from the client: a call is pending until its
// response is written, and a cancellation retracts the call it names,
// because the SDK may drop the cancelled call's response.
func (c *stdioCalls) read(line []byte) {
	msg, err := jsonrpc.DecodeMessage(line)
	req, ok := msg.(*jsonrpc.Request)
	switch {
	case err != nil || !ok:
	case req.IsCall():
		c.mu.Lock()
		c.pending[req.ID] = true
		c.mu.Unlock()
	case req.Method == "notifications/cancelled":
		c.settle(cancelledID(req.Params))
	}
}

// cancelledID returns the request ID a notifications/cancelled names, or
// the zero ID when it names none.
func cancelledID(params json.RawMessage) jsonrpc.ID {
	var p struct {
		RequestID any `json:"requestId"`
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	// UseNumber decodes the ID as the SDK does, so the two compare equal.
	dec.UseNumber()
	_ = dec.Decode(&p)
	id, _ := jsonrpc.MakeID(p.RequestID)
	return id
}

// wrote records a message written to the client.
func (c *stdioCalls) wrote(p []byte) {
	if msg, err := jsonrpc.DecodeMessage(p); err == nil {
		if resp, ok := msg.(*jsonrpc.Response); ok {
			c.settle(resp.ID)
		}
	}
}

func (c *stdioCalls) settle(id jsonrpc.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, id)
	c.changed.Broadcast()
}

// close releases a reader waiting at the end of input. The SDK closes the
// connection when it stops, such as when Run's context ends, and then no
// pending response will be written.
func (c *stdioCalls) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.changed.Broadcast()
}

// waitAnswered returns once no call is pending or the connection closed.
func (c *stdioCalls) waitAnswered() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.pending) > 0 && !c.closed {
		c.changed.Wait()
	}
}

type stdioReader struct {
	r       io.ReadCloser
	calls   *stdioCalls
	partial []byte // the bytes of the current line read so far
}

func (r *stdioReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.scan(p[:n])
	if errors.Is(err, io.EOF) {
		// Bytes that arrive with the end must reach the SDK before the
		// wait, since their requests may be the ones it waits for. A
		// reader at its end returns io.EOF again on the next call.
		if n > 0 {
			return n, nil
		}
		r.calls.waitAnswered()
	}
	return n, err
}

// scan records the calls in the complete lines of p and keeps a partial
// line for the next call. The MCP stdio transport puts one message on each
// line; like the SDK, scan also ends a line at a carriage return.
func (r *stdioReader) scan(p []byte) {
	for len(p) > 0 {
		end := bytes.IndexAny(p, "\r\n")
		if end < 0 {
			r.keep(p)
			return
		}
		r.keep(p[:end])
		r.calls.read(r.partial)
		r.partial = nil
		p = p[end+1:]
	}
}

// keep adds p to the partial line. The SDK ends the connection at a line
// longer than mcp.DefaultMaxLineLength, so keep drops such a line instead
// of buffering all of it.
func (r *stdioReader) keep(p []byte) {
	r.partial = append(r.partial, p...)
	if len(r.partial) > mcp.DefaultMaxLineLength {
		r.partial = nil
	}
}

func (r *stdioReader) Close() error {
	r.calls.close()
	return r.r.Close()
}

type stdioWriter struct {
	w     *push.LineWriter
	calls *stdioCalls
}

// Write records the message after it is written, so that Run does not
// return before the client can read the response. The SDK writes each
// message in one call.
func (w stdioWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.calls.wrote(p)
	return n, err
}

func (w stdioWriter) Close() error { return w.w.Close() }
