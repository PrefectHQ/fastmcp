package fastmcp

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// running counts the requests the server is handling, so that Run and
// Shutdown can wait for every handler to return. Shutting down a transport
// does not end a handler that ignores its context, and the SDK runs
// handlers on goroutines of its own, so nothing else waits for them.
type running struct {
	mu sync.Mutex
	n  int
	// idle is closed when n drops to zero, and replaced when n rises from
	// zero. A channel, unlike a sync.Cond, lets a wait end with a context.
	idle chan struct{}
}

// track is a receiving middleware that counts each request while its
// handler runs.
func (r *running) track(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		r.mu.Lock()
		if r.n == 0 {
			r.idle = make(chan struct{})
		}
		r.n++
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.n--
			if r.n == 0 {
				close(r.idle)
			}
			r.mu.Unlock()
		}()
		return next(ctx, method, req)
	}
}

// wait returns nil once no handler is running, or ctx's error once ctx
// ends. When some are running, it first calls waiting with their number,
// so the operator can tell why shutdown has not finished.
func (r *running) wait(ctx context.Context, waiting func(n int)) error {
	r.mu.Lock()
	n, idle := r.n, r.idle
	r.mu.Unlock()
	if n == 0 {
		return nil
	}
	waiting(n)
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitForHandlers returns nil once no handler of s is running, or ctx's
// error once ctx ends.
func (s *Server) waitForHandlers(ctx context.Context) error {
	return s.running.wait(ctx, func(n int) {
		s.logger().Info("fastmcp: waiting for handlers to return", "running", n)
	})
}
