package fastmcp

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A RequestSnapshot is a copy of what a handler reads from the request it
// serves: its JSON-RPC id, its HTTP headers, and the client's capabilities.
// [Snapshot] takes one, and [Detach] serves a handler from one after the
// request has ended, as a background task does. It marshals to JSON, so it
// can be stored until the task runs.
//
// Header holds every header, credentials included, so store a snapshot as
// carefully as the request's own credentials.
type RequestSnapshot struct {
	ID                 string                  `json:"id,omitempty"`
	Header             http.Header             `json:"header,omitempty"`
	ClientCapabilities *mcp.ClientCapabilities `json:"clientCapabilities,omitempty"`
}

// A RequestSink receives what a detached handler sends toward its client.
// A background task points it at the task's own status, because the
// request the client sent has ended and nothing reads its stream.
type RequestSink struct {
	// Log handles the records a handler writes to [Logger]. Nil discards
	// them.
	Log slog.Handler
	// Progress receives each [Progress] call. Nil drops them.
	Progress func(ctx context.Context, progress, total float64, message string)
}

// Snapshot returns a copy of the request that ctx serves, and false
// outside a request.
func Snapshot(ctx context.Context) (RequestSnapshot, bool) {
	r, ok := requestFrom(ctx)
	if !ok {
		return RequestSnapshot{}, false
	}
	return RequestSnapshot{
		ID:                 r.src.id(),
		Header:             r.src.header().Clone(),
		ClientCapabilities: r.src.clientCapabilities(),
	}, true
}

// Detach returns a context that serves snap as the request in place of any
// live one, so that [Headers], [AllHeaders], [RequestID], and
// [ClientCapabilities] read snap, [Logger] and [Progress] send to sink,
// and [Elicit] and [NeedInput] check snap's capabilities. A tool that an
// [Extension]'s interceptor runs with this context sees the same.
//
// The context keeps ctx's values, deadline, and cancellation. To outlive
// the request, derive ctx from [context.WithoutCancel].
func Detach(ctx context.Context, snap RequestSnapshot, sink RequestSink) context.Context {
	return withRequest(ctx, &request{src: detachedSource{snap: snap, sink: sink}})
}

// requestSource is where a request's details come from, and where the
// records and progress a handler sends go.
type requestSource interface {
	// id returns the JSON-RPC request id as a string, or "".
	id() string
	// header returns the HTTP request's header, or nil on stdio and in
	// memory.
	header() http.Header
	// clientCapabilities returns what the client declared, or nil.
	clientCapabilities() *mcp.ClientCapabilities
	// logHandler returns the handler for Logger's records, or nil when
	// there is nowhere to send them.
	logHandler(ctx context.Context) slog.Handler
	// progress sends a progress notification, when the client asked for
	// one.
	progress(ctx context.Context, progress, total float64, message string)
}

// sourceOf returns the source of the request ctx already serves, which the
// dispatcher or Detach installed, or else the live req.
func sourceOf(ctx context.Context, req mcp.Request) requestSource {
	if r, ok := requestFrom(ctx); ok {
		return r.src
	}
	return newLiveSource(req)
}

// liveSource reads a request the server is answering now, and sends to its
// session.
type liveSource struct {
	req  mcp.Request
	caps *mcp.ClientCapabilities
}

func newLiveSource(req mcp.Request) liveSource {
	src := liveSource{req: req}
	// Every server request type has this method, but mcp.Request does not
	// declare it.
	if r, ok := req.(interface {
		ClientCapabilities() *mcp.ClientCapabilities
	}); ok {
		src.caps = r.ClientCapabilities()
	}
	return src
}

func (l liveSource) id() string {
	raw := l.req.GetID().Raw()
	if raw == nil {
		return ""
	}
	return fmt.Sprint(raw)
}

func (l liveSource) header() http.Header {
	extra := l.req.GetExtra()
	if extra == nil {
		return nil
	}
	return extra.Header
}

func (l liveSource) clientCapabilities() *mcp.ClientCapabilities { return l.caps }

// session returns nil when the request did not come from a server session,
// as in a test that builds a request value by hand.
func (l liveSource) session() *mcp.ServerSession {
	ss, _ := l.req.GetSession().(*mcp.ServerSession)
	return ss
}

func (l liveSource) logHandler(ctx context.Context) slog.Handler {
	ss := l.session()
	if ss == nil {
		return nil
	}
	//nolint:staticcheck // SA1019: 2026-07-28 deprecates logging, but clients still read log notifications.
	return requestLogHandler{ctx: ctx, next: mcp.NewLoggingHandler(ss, nil)}
}

func (l liveSource) progress(ctx context.Context, progress, total float64, message string) {
	// GetMeta on params that are absent would dereference a nil pointer.
	if !mcp.HasParams(l.req) {
		return
	}
	token := l.req.GetParams().GetMeta()["progressToken"]
	ss := l.session()
	if token == nil || ss == nil {
		return
	}
	// A notification that fails to send does not fail the handler,
	// because progress is advisory.
	_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
		ProgressToken: token,
		Progress:      progress,
		Total:         total,
		Message:       message,
	})
}

// detachedSource reads a snapshot and sends to a sink.
type detachedSource struct {
	snap RequestSnapshot
	sink RequestSink
}

func (d detachedSource) id() string          { return d.snap.ID }
func (d detachedSource) header() http.Header { return d.snap.Header }
func (d detachedSource) clientCapabilities() *mcp.ClientCapabilities {
	return d.snap.ClientCapabilities
}

func (d detachedSource) logHandler(context.Context) slog.Handler { return d.sink.Log }

func (d detachedSource) progress(ctx context.Context, progress, total float64, message string) {
	if d.sink.Progress != nil {
		d.sink.Progress(ctx, progress, total, message)
	}
}
