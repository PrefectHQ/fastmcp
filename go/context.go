package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// discardLogger is what Logger returns when there is no client to send to.
var discardLogger = slog.New(slog.DiscardHandler)

// Logger returns a logger that sends each record to the client as a
// notifications/message notification. The client chooses the lowest level
// it receives, per request, with the io.modelcontextprotocol/logLevel _meta
// key; when it sends none, it receives nothing.
// Each notification's data holds the message in msg and the record's
// attributes in extra, which is null for a record without attributes.
//
// Outside a request, as in a unit test that calls a handler directly,
// Logger returns a logger that discards every record. In a context from
// [Detach], it writes to the sink's Log handler.
func Logger(ctx context.Context) *slog.Logger {
	return LoggerNamed(ctx, "")
}

// LoggerNamed is [Logger] with a name that the client sees as the "logger"
// field of each notification, as Python FastMCP's logger_name does. An
// empty name sends no logger field.
//
// The levels beyond slog's four are go-sdk's [mcp.LevelNotice],
// [mcp.LevelCritical], [mcp.LevelAlert], and [mcp.LevelEmergency]; log at
// one with [slog.Logger.Log].
func LoggerNamed(ctx context.Context, name string) *slog.Logger {
	r, ok := requestFrom(ctx)
	if !ok {
		return discardLogger
	}
	h := r.src.logHandler(ctx, name)
	if h == nil {
		return discardLogger
	}
	return slog.New(h)
}

// requestLogHandler passes the request's context to the SDK's handler in
// place of the one the caller logs with. The SDK reads the client's chosen
// level from the request's context, and logger.Info passes
// context.Background, so without this every record would be dropped.
type requestLogHandler struct {
	ctx   context.Context
	next  slog.Handler
	attrs func(slog.Handler) slog.Handler
}

func newRequestLogHandler(ctx context.Context, next slog.Handler) requestLogHandler {
	return requestLogHandler{ctx: ctx, next: next, attrs: func(h slog.Handler) slog.Handler {
		return h.WithGroup("extra")
	}}
}

func (h requestLogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return h.next.Enabled(h.ctx, level)
}

func (h requestLogHandler) Handle(_ context.Context, rec slog.Record) error {
	// The SDK strips every attribute named level, even inside groups.
	// Encode the attributes with slog first so user keys survive and
	// LogValuers such as VerifiedToken still redact their secrets.
	out := slog.NewRecord(time.Time{}, rec.Level, rec.Message, rec.PC)
	out.AddAttrs(slog.Any("extra", h.extra(rec)))
	return h.next.Handle(h.ctx, out)
}

func (h requestLogHandler) extra(rec slog.Record) map[string]json.RawMessage {
	// A LogValuer may log through this same handler while its value is
	// resolved. Each record needs its own buffer, with no lock around it.
	var buf bytes.Buffer
	must.OK(h.attrs(slog.NewJSONHandler(&buf, nil)).Handle(h.ctx, rec))
	var data struct{ Extra map[string]json.RawMessage }
	must.OK(json.Unmarshal(buf.Bytes(), &data))
	return data.Extra
}

func (h requestLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	// Freeze bound values once, as slog's JSON handler does. Replaying
	// the original attributes would call their LogValuers on every log.
	var rec slog.Record
	rec.AddAttrs(attrs...)
	fields := newRequestLogHandler(h.ctx, h.next).extra(rec)
	bound := make([]slog.Attr, 0, len(fields))
	for k, v := range fields {
		bound = append(bound, slog.Any(k, v))
	}
	parent := h.attrs
	h.attrs = func(dst slog.Handler) slog.Handler { return parent(dst).WithAttrs(bound) }
	return h
}

func (h requestLogHandler) WithGroup(name string) slog.Handler {
	parent := h.attrs
	h.attrs = func(dst slog.Handler) slog.Handler { return parent(dst).WithGroup(name) }
	return h
}

// Progress sends a progress notification to the client. A total of 0
// means the total is unknown, and an empty message is left out.
//
// Progress does nothing when the client did not ask for progress on this
// request, and outside a request. A notification that fails to send does
// not fail the handler, because progress is advisory. In a context from
// [Detach], it calls the sink's Progress function.
func Progress(ctx context.Context, progress, total float64, message string) {
	if r, ok := requestFrom(ctx); ok {
		r.src.progress(ctx, progress, total, message)
	}
}

// RequestID returns the JSON-RPC id of the request being handled, or ""
// outside a request.
func RequestID(ctx context.Context) string {
	r, ok := requestFrom(ctx)
	if !ok {
		return ""
	}
	return r.src.id()
}

// Headers returns a copy of the HTTP headers of the request being handled,
// without the credential and connection-level headers that are unsafe to
// forward to another service: Authorization, Cookie, Proxy-Authorization,
// the other proxy and hop-by-hop headers, and Host, Content-Length,
// Content-Type, Accept, and Mcp-Session-Id. This is the set Python
// FastMCP's get_http_headers removes. [AllHeaders] returns all of them.
// Headers returns nil on stdio, in memory, and outside a request.
func Headers(ctx context.Context) http.Header {
	header := AllHeaders(ctx)
	for name := range header {
		if _, withheld := withheldHeaders[name]; withheld {
			delete(header, name)
		}
	}
	return header
}

// AllHeaders returns a copy of every HTTP header of the request being
// handled, including Authorization and Cookie. Use it only where the
// handler must see a credential, and do not forward what it returns.
// AllHeaders returns nil on stdio, in memory, and outside a request.
func AllHeaders(ctx context.Context) http.Header {
	r, ok := requestFrom(ctx)
	if !ok {
		return nil
	}
	return r.src.header().Clone()
}

// credentialHeaders are the headers that hold a credential, by canonical
// name. [Headers] withholds them, and printing a [RequestSnapshot] redacts
// them, with others that [isCredentialHeader] finds by name.
var credentialHeaders = []string{"Authorization", "Cookie", "Proxy-Authorization", "Proxy-Authenticate", "Set-Cookie"}

// withheldHeaders are the headers [Headers] leaves out, by canonical name.
var withheldHeaders = map[string]struct{}{
	"Host":              {},
	"Content-Length":    {},
	"Content-Type":      {},
	"Connection":        {},
	"Transfer-Encoding": {},
	"Upgrade":           {},
	"Te":                {},
	"Keep-Alive":        {},
	"Expect":            {},
	"Accept":            {},
	"Proxy-Connection":  {},
	"Mcp-Session-Id":    {},
}

func init() {
	for _, name := range credentialHeaders {
		withheldHeaders[name] = struct{}{}
	}
}

// SetState stores value under key for the next round of this call. When
// the handler ends the round by asking for input, with [Elicit] or
// [NeedInput], the value goes to the client sealed in the request state,
// and [State] returns it when the client calls again. A value set in a
// round that ends any other way is dropped.
//
// SetState returns an error when value does not marshal to JSON. Outside a
// request it stores nothing.
func SetState(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("fastmcp: state %q does not marshal to JSON: %w", key, err)
	}
	if r, ok := requestFrom(ctx); ok {
		r.putState(key, raw)
	}
	return nil
}

// State returns the value stored under key with [SetState], in this round
// or an earlier one, decoded as T. It returns false when nothing is stored
// under key, when the stored value does not decode as T, and outside a
// request.
func State[T any](ctx context.Context, key string) (T, bool) {
	var value T
	r, ok := requestFrom(ctx)
	if !ok {
		return value, false
	}
	raw, ok := r.getState(key)
	if !ok {
		return value, false
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		var zero T
		return zero, false
	}
	return value, true
}

// ClientCapabilities returns the capabilities the client declared with the
// request being handled. A handler reads it to ask only for input the
// client can give: a round that asks for input the client did not declare
// a capability for fails with the protocol's missing-capability error.
//
// ClientCapabilities never returns nil. Outside a request, and when the
// client declared none, it returns an empty value.
func ClientCapabilities(ctx context.Context) *mcp.ClientCapabilities {
	r, ok := requestFrom(ctx)
	if !ok {
		return &mcp.ClientCapabilities{}
	}
	return r.capabilities()
}
