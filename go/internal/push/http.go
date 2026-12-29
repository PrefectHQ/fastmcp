package push

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Handler returns h with each request's response writer wrapped so that
// the calls under the request's context can push on its SSE stream, each
// push bounded by timeout. h is go-sdk's stateless Streamable HTTP
// handler, which connects a session for each POST with the request's
// context.
func Handler(h http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &responseWriter{lock: newWriteLock(), w: w, timeout: timeout, serverDeadline: serverDeadline(r)}
		h.ServeHTTP(rw, r.WithContext(withStream(r.Context(), rw)))
		// w must not be used once ServeHTTP returns, and a pusher whose
		// handler outlived the request could still try.
		rw.lock.lock()
		defer rw.lock.unlock()
		rw.finished = true
	})
}

// serverDeadline returns the write deadline the HTTP server serving r set
// from its WriteTimeout, as of when the handler starts, or the zero time
// when it set none.
func serverDeadline(r *http.Request) time.Time {
	srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server)
	if !ok || srv.WriteTimeout <= 0 {
		return time.Time{}
	}
	return time.Now().Add(srv.WriteTimeout)
}

// responseWriter is the writer go-sdk gets for one POST. Its lock
// serializes the SDK's writes, each one whole SSE event or comment, with
// pushes. It never touches the headers itself: the SDK sets them before
// the handler runs, and a push's first Write sends them.
type responseWriter struct {
	lock    writeLock
	w       http.ResponseWriter
	timeout time.Duration
	// serverDeadline is the HTTP server's write deadline for the whole
	// response, which each push puts back after its own.
	serverDeadline time.Time
	// pushed is set once a push starts, after which the status is 200
	// and the body is an event stream.
	pushed bool
	// reframe is set when the SDK sends an error status after a push: the
	// SDK's next Write is a bare JSON-RPC error response, which has to be
	// an SSE event on a stream that is already open.
	reframe bool
	// broken is the error of a push that failed, which may have left part
	// of an event behind.
	broken error
	// finished is set once ServeHTTP has returned.
	finished bool
}

func (rw *responseWriter) Header() http.Header { return rw.w.Header() }

// WriteHeader sends code, unless a push already sent 200. The SDK sends a
// -32601, -32602, -32021, or -32022 error with a 404 or 400 when it has not
// written to the stream itself, and it does not count pushes as writes.
func (rw *responseWriter) WriteHeader(code int) {
	rw.lock.lock()
	defer rw.lock.unlock()
	if rw.pushed {
		rw.reframe = code < 200 || code > 299
		return
	}
	rw.w.WriteHeader(code)
}

func (rw *responseWriter) Write(p []byte) (int, error) {
	rw.lock.lock()
	defer rw.lock.unlock()
	if !rw.reframe {
		return rw.w.Write(p)
	}
	rw.reframe = false
	if err := rw.writeEvent(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// FlushError flushes under the lock. The SDK flushes through
// http.ResponseController, which calls FlushError before it tries Unwrap,
// so a flush never runs during a push.
func (rw *responseWriter) FlushError() error {
	rw.lock.lock()
	defer rw.lock.unlock()
	return http.NewResponseController(rw.w).Flush()
}

// Flush is FlushError for code that asserts http.Flusher.
func (rw *responseWriter) Flush() { _ = rw.FlushError() }

// Unwrap returns the client's writer, for http.ResponseController's other
// methods.
func (rw *responseWriter) Unwrap() http.ResponseWriter { return rw.w }

func (rw *responseWriter) push(ctx context.Context, p *Pusher, msg []byte) error {
	deadline := time.Now().Add(rw.timeout)
	if err := rw.lock.lockBy(ctx, deadline); err != nil {
		return err
	}
	defer rw.lock.unlock()
	switch {
	case p.closed || rw.finished:
		return ErrClosed
	case rw.broken != nil:
		return rw.broken
	}
	rw.pushed = true
	if !rw.serverDeadline.IsZero() && rw.serverDeadline.Before(deadline) {
		deadline = rw.serverDeadline
	}
	rc := http.NewResponseController(rw.w)
	// A writer without deadlines, such as one wrapped by middleware that
	// has no Unwrap, is written without one.
	_ = rc.SetWriteDeadline(deadline)
	err := rw.writeEvent(msg)
	// The SDK's later writes keep the server's own limit on the response,
	// or none, whether or not the handler pushed.
	_ = rc.SetWriteDeadline(rw.serverDeadline)
	rw.broken = err
	return err
}

func (rw *responseWriter) close(p *Pusher) {
	rw.lock.lock()
	defer rw.lock.unlock()
	p.closed = true
}

// writeEvent writes data as one SSE message event, in one Write as the
// SDK does, and flushes it. A writer that cannot flush sends the event
// when it fills its buffer or the response ends.
func (rw *responseWriter) writeEvent(data []byte) error {
	event := make([]byte, 0, len("event: message\ndata: \n\n")+len(data))
	event = append(event, "event: message\ndata: "...)
	event = append(append(event, data...), "\n\n"...)
	if _, err := rw.w.Write(event); err != nil {
		return err
	}
	if err := http.NewResponseController(rw.w).Flush(); !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}
