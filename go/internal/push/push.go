// Package push sends JSON-RPC notifications that go-sdk has no API for,
// such as notifications/events/event, on the stream of the request in a
// context.
//
// go-sdk sends only the standard notifications: a server session's sending
// table is fixed, and its connection is unexported. So the port writes
// these notifications below the SDK, at the writer the SDK writes to, and
// serializes its writes with the SDK's:
//
//   - Over Streamable HTTP, [Handler] wraps the response writer of each
//     POST and writes each notification as one whole SSE event.
//   - Over stdio and in memory, a [LineWriter] wraps the writer under the
//     SDK's mcp.IOTransport and writes each notification as one whole line.
//     The port never wraps the mcp.Connection, because go-sdk tells its
//     own connection the session's protocol version through an unexported
//     method, and without it a 2026-07-28 cancelled call would still get
//     its response.
//
// [Scope], a receiving middleware, gives each call a [Pusher] for the
// stream in its context and closes it when the call's handler returns,
// before the SDK writes the response. [From] returns it.
//
// This rests on go-sdk behavior that is not API. The tests in
// sdk_http_contract_test.go and sdk_io_contract_test.go pin each piece,
// against a bare go-sdk server, so a go-sdk upgrade that changes one fails
// them:
//
//   - go-sdk writes each SSE event, and each keep-alive comment, with one
//     Write call, and each stdio message as one Write of one line.
//   - Stateless HTTP connects a session for each POST with the request's
//     context, and a handler's context derives from it; over stdio and in
//     memory, from the context passed to Connect or Run.
//   - go-sdk sets the SSE headers before the handler runs, and answers a
//     call with an SSE stream when JSONResponse is off.
//   - Under 2026-07-28, go-sdk sends a -32601, -32602, -32021, or -32022
//     error with its own HTTP status and no SSE framing when it has not
//     written to the stream itself, even after a push.
//   - go-sdk writes a call's response after its receiving middleware
//     returns.
//   - go-sdk's stateless ServeHTTP returns only after the POST's handlers
//     have, even when the client has gone away. [Handler] refuses pushes
//     once ServeHTTP returns all the same, because a push to a finished
//     response writer can panic on HTTP/2.
//   - Over mcp.IOTransport, go-sdk drops the response to a call the client
//     cancelled.
package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrClosed is the error from [Pusher.Notify] after the handler of the
// pusher's request has returned. Its stream then carries the response, or
// has ended.
var ErrClosed = errors.New("push: the request's handler has returned")

// A Pusher sends notifications on the stream of one request. Its methods
// are safe to call from many goroutines, until the request's handler
// returns.
//
// Each push is bounded by the stream's push timeout, which covers waiting
// for the stream and writing to it, and by its context while it waits.
// A write in progress is not interrupted by its context, as go-sdk's own
// writes are not; over HTTP the push timeout ends it.
type Pusher struct {
	stream stream
	// id is the JSON-RPC ID of the pusher's request.
	id jsonrpc.ID
	// closed is set when the request's handler returns. The stream's lock
	// guards it, so that no push is in progress once it is set.
	closed bool
}

// Notify sends a JSON-RPC notification with method and params, which
// must encode to JSON. It returns once the notification is written, or
// with the error that stopped it: ctx's error when ctx ends while it waits
// for the stream, and an error wrapping os.ErrDeadlineExceeded when the
// push timeout passes. After a write fails, every later push on an HTTP
// stream returns the same error, because the stream may hold part of an
// event.
func (p *Pusher) Notify(ctx context.Context, method string, params any) error {
	msg, err := json.Marshal(notification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("push: encoding %s: %w", method, err)
	}
	return p.stream.push(ctx, p, msg)
}

// RequestID returns the JSON-RPC ID of the pusher's request: an int64 or
// a string, as the client sent it. A notification that names the request
// it belongs to, such as an events/stream frame, carries it as is.
func (p *Pusher) RequestID() any { return p.id.Raw() }

// notification is a JSON-RPC notification. encoding/json compacts what a
// json.Marshaler returns, so a message never holds a raw newline, which
// would split its line or its SSE data field.
type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// A stream is where pushes from the requests in a context are written: one
// HTTP response, or one stdio or in-memory connection.
type stream interface {
	// push writes msg, a JSON-RPC message, for p, unless p is closed or
	// ctx ends first.
	push(ctx context.Context, p *Pusher, msg []byte) error
	// close closes p, once no push of p's is in progress.
	close(p *Pusher)
}

type streamKey struct{}

type pusherKey struct{}

func withStream(ctx context.Context, s stream) context.Context {
	return context.WithValue(ctx, streamKey{}, s)
}

// Scope is a go-sdk receiving middleware that gives each call a [Pusher]
// on the stream in its context, and closes the pusher when the call's
// handler returns. go-sdk writes the response only after that, so no push
// can follow the response, and an HTTP push cannot race go-sdk's own
// changes to the response headers. A notification gets no pusher: it has
// no stream of its own.
func Scope(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		s, ok := ctx.Value(streamKey{}).(stream)
		if !ok || strings.HasPrefix(method, "notifications/") {
			return next(ctx, method, req)
		}
		p := &Pusher{stream: s}
		// go-sdk always passes the request; a caller outside it may not.
		if req != nil {
			p.id = req.GetID()
		}
		defer s.close(p)
		return next(context.WithValue(ctx, pusherKey{}, p), method, req)
	}
}

// From returns the pusher for the request in ctx. It returns false when
// the request has no stream to push on: when it is a notification, or
// when the server was connected to a transport other than the port's.
func From(ctx context.Context) (*Pusher, bool) {
	p, ok := ctx.Value(pusherKey{}).(*Pusher)
	return p, ok
}
