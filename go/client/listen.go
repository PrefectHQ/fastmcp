package client

import (
	"context"
	"errors"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrNoListChangedStream is returned by [Client.ReopenListChanged] when the
// client never opened a list-changed stream: it has no list-changed
// handler for anything the server advertises listChanged for.
var ErrNoListChangedStream = errors.New("the client has no list-changed stream to reopen")

// WithListenEnded sets the handler called when a subscriptions/listen
// stream ends while the client is open: the stream for the list-changed
// handlers, which the client opens when it connects, or the stream of a
// [Client.Subscribe]. A server ends these streams when it shuts down or
// restarts, and a dropped connection ends them too. params says what the
// stream carried, and err why it ended, or is nil when the server ended
// it with a result. The client does not reopen a stream itself, since a
// server that refuses one would refuse it again at once: call
// [Client.ReopenListChanged] or [Client.Subscribe], from the handler or
// later. Notifications sent while no stream is open are lost, so list
// again after reopening.
func WithListenEnded(h func(ctx context.Context, params *mcp.SubscriptionsListenParams, err error)) Option {
	return func(s *settings) { s.listenEnded = h }
}

// listenWatch watches the client's subscriptions/listen streams, from a
// sending middleware, since the SDK opens and ends them on its own.
type listenWatch struct {
	ended func(context.Context, *mcp.SubscriptionsListenParams, error)
	// life ends when the client closes.
	life context.Context
	stop context.CancelFunc

	mu sync.Mutex
	// next and req send the list-changed stream's request again.
	next mcp.MethodHandler
	req  mcp.Request
	open bool
	// lapsed holds the URIs whose resource stream ended, which the SDK
	// still counts as subscribed until its listen call has returned.
	lapsed map[string]bool
}

func newListenWatch(ended func(context.Context, *mcp.SubscriptionsListenParams, error)) *listenWatch {
	life, stop := context.WithCancel(context.Background())
	return &listenWatch{ended: ended, life: life, stop: stop, lapsed: map[string]bool{}}
}

func (w *listenWatch) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "subscriptions/listen" {
			return next(ctx, method, req)
		}
		params, _ := req.GetParams().(*mcp.SubscriptionsListenParams)
		if len(params.Notifications.ResourceSubscriptions) == 0 {
			w.mu.Lock()
			w.next, w.req, w.open = next, req, true
			w.mu.Unlock()
		}
		return w.watch(ctx, next, req, params)
	}
}

// watch sends a subscriptions/listen request and, when its stream ends
// for a reason other than the client ending it, calls the handler.
func (w *listenWatch) watch(ctx context.Context, next mcp.MethodHandler, req mcp.Request, params *mcp.SubscriptionsListenParams) (mcp.Result, error) {
	res, err := next(ctx, "subscriptions/listen", req)
	w.mu.Lock()
	resources := params.Notifications.ResourceSubscriptions
	if len(resources) == 0 {
		w.open = false
	}
	for _, uri := range resources {
		w.lapsed[uri] = true
	}
	w.mu.Unlock()
	if ctx.Err() == nil && w.life.Err() == nil && w.ended != nil {
		w.ended(w.life, params, err)
	}
	return res, err
}

// lapse reports whether the resource stream for uri ended, and forgets
// that it did.
func (w *listenWatch) lapse(uri string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	lapsed := w.lapsed[uri]
	delete(w.lapsed, uri)
	return lapsed
}

// ReopenListChanged opens the stream that carries the notifications of
// the list-changed handlers again, after [WithListenEnded] reports that it
// ended. It returns at once, without waiting for the server to accept the
// stream, and does nothing while the stream is open. It returns
// [ErrNoListChangedStream] when the client never opened one.
func (c *Client) ReopenListChanged() error {
	w := c.listen
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next == nil {
		return ErrNoListChangedStream
	}
	if w.open {
		return nil
	}
	w.open = true
	params, _ := w.req.GetParams().(*mcp.SubscriptionsListenParams)
	go func() { _, _ = w.watch(w.life, w.next, w.req, params) }()
	return nil
}
