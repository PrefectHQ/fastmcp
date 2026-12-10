package fastmcp

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// running counts the requests the server is handling, so that Run can wait
// for every handler to return before it does. Shutting down a transport
// does not end a handler that ignores its context, and the SDK runs
// handlers on goroutines of its own, so nothing else waits for them.
type running struct {
	mu   sync.Mutex
	n    int
	idle sync.Cond
}

func newRunning() *running {
	r := &running{}
	r.idle.L = &r.mu
	return r
}

// track is a receiving middleware that counts each request while its
// handler runs.
func (r *running) track(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		r.mu.Lock()
		r.n++
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.n--
			if r.n == 0 {
				r.idle.Broadcast()
			}
			r.mu.Unlock()
		}()
		return next(ctx, method, req)
	}
}

// wait returns once no handler is running. When some are, it first calls
// waiting with their number, so the operator can tell why shutdown has not
// finished.
func (r *running) wait(waiting func(n int)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n > 0 {
		waiting(r.n)
	}
	for r.n > 0 {
		r.idle.Wait()
	}
}

// waitForHandlers returns once no handler of s is running.
func (s *Server) waitForHandlers() {
	s.running.wait(func(n int) {
		s.logger().Info("fastmcp: waiting for handlers to return", "running", n)
	})
}
