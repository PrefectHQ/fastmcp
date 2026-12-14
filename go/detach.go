package fastmcp

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A RequestSnapshot is a copy of what a handler reads from the request it
// serves: its JSON-RPC id and method, its _meta, its HTTP headers, the
// client's capabilities, and the access token it was authenticated with.
// [Snapshot] takes one, and [Detach] serves a handler from one after the
// request has ended, as a background task does. It marshals to JSON, so it
// can be stored until the task runs.
//
// Header and AccessToken hold credentials, so store a snapshot as
// carefully as the request's own credentials. The fmt verbs,
// [RequestSnapshot.String], and [log/slog] redact the bearer token and
// credential header values. Header matching ignores case and treats "_"
// as "-". It covers names containing "api-key", "apikey", "subscription-key",
// "functions-key", "dpop", "token", "secret", "password", "session", "auth",
// "cookie", or "credential". JSON encoding keeps credentials for storage.
// fmt cannot redact a snapshot held in an unexported field of your own
// struct, so keep one in an exported field or print its String.
type RequestSnapshot struct {
	ID                 string                  `json:"id,omitempty"`
	Method             string                  `json:"method,omitempty"`
	Meta               map[string]any          `json:"meta,omitempty"`
	Header             http.Header             `json:"header,omitempty"`
	ClientCapabilities *mcp.ClientCapabilities `json:"clientCapabilities,omitempty"`
	AccessToken        *VerifiedToken          `json:"accessToken,omitempty"`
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
	// StateTTL is how long the request state stays valid when a detached
	// handler asks for input with [Elicit] or [NeedInput]. Zero uses the
	// server's [WithStateTTL]. A background task sets it to the task's own
	// time to live, so answers that arrive while the task waits for them
	// still work.
	StateTTL time.Duration
}

// Snapshot returns a copy of the request that ctx serves, and false
// outside a request.
func Snapshot(ctx context.Context) (RequestSnapshot, bool) {
	r, ok := requestFrom(ctx)
	if !ok {
		return RequestSnapshot{}, false
	}
	token, _ := AccessToken(ctx)
	return RequestSnapshot{
		ID:                 r.src.id(),
		Method:             r.src.method(),
		Meta:               r.src.meta(),
		Header:             r.src.header().Clone(),
		ClientCapabilities: r.src.clientCapabilities(),
		AccessToken:        token,
	}, true
}

// Detach returns a context that serves snap as the request in place of any
// live one, so that [Headers], [AllHeaders], [RequestID], [RequestMeta], [ClientID],
// [ProtocolVersion], [ClientCapabilities], and [AccessToken] read snap,
// [Logger] and [Progress] send to sink, and [Elicit] and [NeedInput] check
// snap's capabilities. A tool that an [Extension]'s interceptor runs with
// this context sees the same.
//
// The context keeps ctx's values, deadline, and cancellation, except the
// tool lists the request read for its lookups, so a handler that runs
// later finds tools as they are then. To outlive the request, derive ctx
// from [context.WithoutCancel]. A snapshot with no
// AccessToken leaves the context's own token, if it has one.
func Detach(ctx context.Context, snap RequestSnapshot, sink RequestSink) context.Context {
	if snap.AccessToken != nil {
		ctx = withAccessToken(ctx, snap.AccessToken)
	}
	// The server of the request ctx was made inside, if any, keeps serving
	// the detached one, so ServerFrom and MasksErrorDetails still answer.
	var server *Server
	if live, ok := requestFrom(ctx); ok {
		server = live.server
	}
	// The lists that the request read are the request's: a detached
	// handler may run long after it, so it reads them again.
	ctx = context.WithValue(ctx, toolLookupsKey{}, nil)
	return withRequest(ctx, &request{server: server, src: detachedSource{snap: snap, sink: sink}})
}

// requestSource is where a request's details come from, and where the
// records and progress a handler sends go.
type requestSource interface {
	// id returns the JSON-RPC request id as a string, or "".
	id() string
	// method returns the JSON-RPC method, or "" when it is not known.
	method() string
	// meta returns a copy of the request's _meta, or nil.
	meta() map[string]any
	// header returns the HTTP request's header, or nil on stdio and in
	// memory.
	header() http.Header
	// clientCapabilities returns what the client declared, or nil.
	clientCapabilities() *mcp.ClientCapabilities
	// logHandler returns the handler for Logger's records, whose
	// notifications name logger, or nil when there is nowhere to send them.
	logHandler(ctx context.Context, logger string) slog.Handler
	// progress sends a progress notification, when the client asked for
	// one.
	progress(ctx context.Context, progress, total float64, message string)
}

// sourceOf returns the source of the request ctx already serves, which the
// dispatcher or Detach installed, or else the live req for method.
func sourceOf(ctx context.Context, method string, req mcp.Request) requestSource {
	if r, ok := requestFrom(ctx); ok {
		return r.src
	}
	return newLiveSource(method, req)
}

// liveSource reads a request the server is answering now, and sends to its
// session.
type liveSource struct {
	req  mcp.Request
	name string
	caps *mcp.ClientCapabilities
}

func newLiveSource(method string, req mcp.Request) liveSource {
	src := liveSource{req: req, name: method}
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

func (l liveSource) method() string { return l.name }

func (l liveSource) meta() map[string]any {
	// GetMeta on params that are absent would dereference a nil pointer.
	if !mcp.HasParams(l.req) {
		return nil
	}
	return maps.Clone(l.req.GetParams().GetMeta())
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

func (l liveSource) logHandler(ctx context.Context, logger string) slog.Handler {
	ss := l.session()
	if ss == nil {
		return nil
	}
	//nolint:staticcheck // SA1019: 2026-07-28 deprecates logging, but clients still read log notifications.
	return requestLogHandler{ctx: ctx, next: mcp.NewLoggingHandler(ss, &mcp.LoggingHandlerOptions{LoggerName: logger})}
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

func (d detachedSource) id() string           { return d.snap.ID }
func (d detachedSource) method() string       { return d.snap.Method }
func (d detachedSource) meta() map[string]any { return maps.Clone(d.snap.Meta) }
func (d detachedSource) header() http.Header  { return d.snap.Header }
func (d detachedSource) clientCapabilities() *mcp.ClientCapabilities {
	return d.snap.ClientCapabilities
}

func (d detachedSource) logHandler(context.Context, string) slog.Handler { return d.sink.Log }

func (d detachedSource) progress(ctx context.Context, progress, total float64, message string) {
	if d.sink.Progress != nil {
		d.sink.Progress(ctx, progress, total, message)
	}
}
