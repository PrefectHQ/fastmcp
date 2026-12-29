package client

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// errClosed is why work the client started ends when [Client.Close] is
// called.
var errClosed = fmt.Errorf("client: the client is closed: %w", mcp.ErrConnectionClosed)

// A lifetime is what [Client.Close] ends. go-sdk's session close waits for
// every request in flight, and an event stream, a poll, or a task's
// tasks/get runs under its caller's context, which may never end. So that
// work also runs under ctx, which Close cancels before it closes the
// session.
type lifetime struct {
	ctx context.Context
	end context.CancelFunc
	// running counts the subscriptions still running, which Close waits
	// for; closed refuses new ones once Close has begun.
	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
}

func newLifetime() *lifetime {
	ctx, end := context.WithCancel(context.Background())
	return &lifetime{ctx: ctx, end: end}
}

// bind returns a context that ends when ctx does or when the client is
// closed, whose cause is then errClosed.
func (c *Client) bind(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(c.life.ctx, func() { cancel(errClosed) })
	return ctx, func() {
		stop()
		cancel(nil)
	}
}

// closedBy reports whether ctx, from bind, ended because the client was
// closed.
func closedBy(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errClosed) }

// start runs run in a goroutine that Close waits for, and reports false,
// without running it, once Close has begun.
func (c *Client) start(run func()) bool {
	c.life.mu.Lock()
	defer c.life.mu.Unlock()
	if c.life.closed {
		return false
	}
	c.life.running.Go(run)
	return true
}

// endWork ends the subscriptions and task polls the client started, and
// waits for the subscriptions to finish.
func (c *Client) endWork() {
	c.life.mu.Lock()
	c.life.closed = true
	c.life.mu.Unlock()
	c.life.end()
	c.life.running.Wait()
}
