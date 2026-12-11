package fastmcp

import (
	"context"
	"net/http"
	"sync"
)

// Stopping returns a channel that is closed when the server handling the
// request in ctx starts to shut down: when [Server.Run] starts to shut
// down its HTTP server, when the http.Server that serves [Server.Handler]
// starts its Shutdown, or when [Server.Shutdown] begins. Shutdown waits
// for every handler to return before it stops the extensions, so a
// handler that holds its request open until the client goes away, such as
// one that streams events, returns once this channel is closed. Outside a
// request it returns nil, which a select never receives from.
func Stopping(ctx context.Context) <-chan struct{} {
	s, ok := ServerFrom(ctx)
	if !ok {
		return nil
	}
	return s.stop.channel()
}

// A stopSignal is the server's shutdown signal: a channel closed when the
// server starts to shut down, and replaced when it starts again. Its zero
// value is ready to use.
type stopSignal struct {
	mu     sync.Mutex
	ch     chan struct{}
	closed bool
}

// channel returns the channel that the next shutdown closes.
func (s *stopSignal) channel() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

// stop closes the channel, once.
func (s *stopSignal) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	if !s.closed {
		close(s.ch)
		s.closed = true
	}
}

// reset replaces a closed channel, so that a server started again after a
// shutdown serves requests that are not already stopping.
func (s *stopSignal) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		s.ch, s.closed = nil, false
	}
}

// stopWithHTTPServer returns r with the server's stop channel in its
// context, for the subscriptions/listen that httpScope ends, and has the
// http.Server serving r, the first time it serves one, close that channel
// when its Shutdown begins. http.Server.Shutdown waits for every request,
// and a handler that holds its request open until Stopping would
// otherwise keep it waiting, though docs/running.md has a program shut
// its HTTP server down before calling Server.Shutdown.
func (s *Server) stopWithHTTPServer(r *http.Request) *http.Request {
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok {
		if _, seen := s.httpServers.LoadOrStore(srv, true); !seen {
			srv.RegisterOnShutdown(s.stop.stop)
		}
	}
	if _, ok := r.Context().Value(stoppingKey{}).(<-chan struct{}); ok {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), stoppingKey{}, s.stop.channel()))
}
