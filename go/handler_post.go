package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// posted returns h with each POST's body read whole, at most limit bytes
// of it, so that the endpoint can see what it holds before the SDK does:
//
//   - A body over the limit gets 413, as go-sdk answers one.
//   - A tools/call that the routing refuses with an HTTP status of its
//     own, such as a provider tool's header mismatch, which is 400, gets
//     that status (see statusSlot).
//   - A notification runs through the middleware chain once go-sdk has
//     accepted it.
func (s *Server) posted(h http.Handler, limit int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			h.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, fmt.Sprintf("request body exceeds %d bytes", mbe.Limit), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read body", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r = s.screenParamHeaders(r, body)
		ctx, slot := withStatusSlot(r.Context())
		note, isNote := parseNotification(body, r.Header)
		if isNote {
			ctx = context.WithValue(ctx, deliveredKey{}, true)
		}
		sw := &statusWriter{
			ResponseWriter: w, slot: slot, note: isNote, id: requestID(body),
			legacy: legacyVersion(r.Header.Get(protocolVersionHeader), body),
		}
		h.ServeHTTP(sw, r.WithContext(ctx))
		if isNote && sw.status == http.StatusAccepted {
			// The client has its answer once go-sdk accepts the
			// notification, as a Python server answers before its hooks
			// run, so a slow hook does not hold the client.
			_ = http.NewResponseController(w).Flush()
			s.deliverNotification(withHTTPVersion(withTransport(r.Context(), transportHTTP), r), note)
		}
	})
}

// A statusWriter records the status the SDK answers with and, when the
// request's statusSlot holds a refusal, writes the response that is still
// the refusal's own error with the slot's status as application/json, as
// go-sdk writes the header mismatches it finds itself, in place of the SSE
// event the SDK sends with 200. Anything else keeps the 200: a result that
// middleware answered with in place of the error, and an event written
// first, such as a progress notification, after which the response is an
// SSE stream.
type statusWriter struct {
	http.ResponseWriter
	slot *statusSlot
	// note is set for a POST that holds a notification.
	note bool
	// id is the ID of the request the POST holds, or nil.
	id json.RawMessage
	// status is the first status written, or 0.
	status int
	// legacy is the requested version for a possible protocol refusal.
	legacy string
	// held delays the SDK's headers until the first write identifies
	// a version refusal or an SSE event carrying a refusal from the slot.
	held bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status != 0 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.status = code
	if code == http.StatusAccepted && w.note {
		// An empty body with its length given is complete once flushed,
		// so the client can reuse the connection without closing it,
		// which would end the context of the hooks still running.
		w.Header().Set("Content-Length", "0")
	}
	if code == http.StatusOK && w.slot.get() != 0 || code == http.StatusBadRequest && w.legacy != "" {
		w.held = true
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if !w.held {
		return w.ResponseWriter.Write(b)
	}
	w.held = false
	if w.status == http.StatusBadRequest {
		return w.writeLegacyError(b)
	}
	// go-sdk writes each SSE event with one Write call, so b is a whole
	// event.
	data := sseData(b)
	status, code := w.slot.refusal()
	if !isErrorResponse(data, w.id, code) {
		w.ResponseWriter.WriteHeader(http.StatusOK)
		return w.ResponseWriter.Write(b)
	}
	h := w.Header()
	h.Del("Connection")
	h.Del("X-Accel-Buffering")
	h.Set("Content-Type", "application/json")
	w.ResponseWriter.WriteHeader(status)
	if _, err := w.ResponseWriter.Write(data); err != nil {
		return 0, err
	}
	return len(b), nil
}

// isErrorResponse reports whether data is the JSON-RPC response to the
// request with ID id, and an error with code.
func isErrorResponse(data, id json.RawMessage, code int64) bool {
	var msg struct {
		ID    json.RawMessage `json:"id"`
		Error *struct {
			Code int64 `json:"code"`
		} `json:"error"`
	}
	return json.Unmarshal(data, &msg) == nil && msg.Error != nil && msg.Error.Code == code &&
		sameJSON(msg.ID, id)
}

// sameJSON reports whether a and b are the same JSON value written alike
// but for whitespace, which is how a JSON-RPC response echoes its
// request's ID.
func sameJSON(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	return len(a) > 0 && json.Compact(&ca, a) == nil && json.Compact(&cb, b) == nil && bytes.Equal(ca.Bytes(), cb.Bytes())
}

// requestID returns the ID of the JSON-RPC message body holds, or nil
// when it has none or is not one message.
func requestID(body []byte) json.RawMessage {
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(body, &msg)
	return msg.ID
}

// Flush flushes unless the status is held back, because flushing would
// send the 200 the slot replaces.
func (w *statusWriter) Flush() {
	if !w.held {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

// Unwrap returns the writer w wraps, for [http.ResponseController].
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// sseData returns the data of an SSE event, its data lines joined by
// newlines.
func sseData(event []byte) []byte {
	var data [][]byte
	for line := range bytes.SplitSeq(event, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(rest, []byte(" ")))
		}
	}
	return bytes.Join(data, []byte("\n"))
}

// deliveredKey marks the context of a POST whose notification the
// endpoint runs through the middleware chain itself.
type deliveredKey struct{}

// stoppingKey keys the channel that [Server.Run] closes when it starts to
// shut down HTTP, in the context of every request it serves.
type stoppingKey struct{}

// httpScope is a receiving middleware for what arrives over HTTP:
//
//   - It drops a notification that the HTTP endpoint delivers itself.
//     go-sdk's stateless handler closes a POST's session as soon as it has
//     answered 202, which may be before or after the session hands the
//     notification on, so it reaches the server only sometimes; the
//     endpoint delivers it every time instead, and this keeps it from
//     arriving twice.
//   - It ends a subscriptions/listen when Run starts to shut down, with
//     the result the spec gives a listen the server ends. go-sdk's listen
//     waits for its context, and the request's context ends only when its
//     connection closes, so without this every shutdown with a client
//     listening would wait for the shutdown timeout.
func httpScope(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if ctx.Value(deliveredKey{}) != nil && strings.HasPrefix(method, "notifications/") {
			return nil, nil
		}
		if stopping, ok := ctx.Value(stoppingKey{}).(<-chan struct{}); ok && method == "subscriptions/listen" {
			listenCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() {
				select {
				case <-stopping:
					cancel()
				case <-listenCtx.Done():
				}
			}()
			ctx = listenCtx
		}
		return next(ctx, method, req)
	}
}

// A notification is a JSON-RPC notification from the client, as the
// SDK's request value that the middleware gets.
type notification struct {
	method string
	req    mcp.Request
}

// parseNotification returns the notification body holds, and false when
// it holds anything else: a request, a batch, a notification the server
// has no request type for, which go-sdk refuses, or something that is not
// JSON-RPC at all, which go-sdk answers.
func parseNotification(body []byte, header http.Header) (notification, bool) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	// go-sdk reads "id": null as no ID, and so answers the message as a
	// notification, so the endpoint delivers it as one.
	if json.Unmarshal(body, &msg) != nil || msg.ID != nil && string(msg.ID) != "null" || msg.Method == "" {
		return notification{}, false
	}
	extra := &mcp.RequestExtra{Header: header}
	var req mcp.Request
	var params any
	switch msg.Method {
	case "notifications/progress":
		r := &mcp.ProgressNotificationServerRequest{Params: &mcp.ProgressNotificationParams{}, Extra: extra}
		req, params = r, r.Params
	case "notifications/cancelled":
		r := &mcp.ServerRequest[*mcp.CancelledParams]{Params: &mcp.CancelledParams{}, Extra: extra}
		req, params = r, r.Params
	case "notifications/roots/list_changed":
		// The SDK still accepts this notification through roots'
		// deprecation window, so middleware still sees it.
		r := &mcp.RootsListChangedRequest{Params: &mcp.RootsListChangedParams{}, Extra: extra} //nolint:staticcheck // SA1019: see above
		req, params = r, r.Params
	case "notifications/initialized":
		r := &mcp.InitializedRequest{Params: &mcp.InitializedParams{}, Extra: extra}
		req, params = r, r.Params
	default:
		return notification{}, false
	}
	if len(msg.Params) > 0 && json.Unmarshal(msg.Params, params) != nil {
		return notification{}, false
	}
	return notification{method: msg.Method, req: req}, true
}

// deliverNotification runs n through the server's middleware chain, and
// its Telemetry, as the dispatcher runs one that go-sdk hands on over stdio
// or in memory, and counts it as a running handler meanwhile. The chain's
// end does nothing: go-sdk's own handling of these notifications acts on a
// session, which a stateless POST does not outlive. An error has no one to
// go to, so it is logged.
func (s *Server) deliverNotification(ctx context.Context, n notification) {
	run := s.running.track(func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		ctx = withRequest(ctx, &request{server: s, src: newLiveSource(method, req)})
		return s.atBoundary(method, req, func() (mcp.Result, error) {
			return s.traced(ctx, method, req, func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				return s.serveChain(ctx, method, req, func(context.Context, string, mcp.Request) (mcp.Result, error) {
					return nil, nil
				})
			})
		})
	})
	if _, err := run(ctx, n.method, n.req); err != nil {
		s.logger().Warn("fastmcp: a notification's middleware failed", "method", n.method, "error", err)
	}
}
