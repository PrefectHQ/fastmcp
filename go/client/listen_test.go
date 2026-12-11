package client_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
)

// restarting returns a changing server that ends the first
// subscriptions/listen stream for resources when resources is set, or the
// first one for list changes otherwise, with an error, as a server that
// restarts does.
func restarting(resources bool) *mcp.Server {
	s := changing()
	var ended atomic.Bool
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "subscriptions/listen" {
				return next(ctx, method, req)
			}
			params, _ := req.GetParams().(*mcp.SubscriptionsListenParams)
			if (len(params.Notifications.ResourceSubscriptions) > 0) == resources && ended.CompareAndSwap(false, true) {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "restarting"}
			}
			return next(ctx, method, req)
		}
	})
	return s
}

func TestReopenListChangedResumesAStreamTheServerEnded(t *testing.T) {
	t.Parallel()
	s := restarting(false)
	ended, tools := make(chan error, 1), make(chan struct{}, 1)
	acks := ackWatcher{acked: make(chan struct{}, 1)}
	c := connectRaw(t, s, client.WithExtension(acks),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) { tools <- struct{}{} }),
		client.WithListenEnded(func(_ context.Context, _ *mcp.SubscriptionsListenParams, err error) { ended <- err }))
	if err := arrival(t, ended); err == nil {
		t.Fatal("the stream ended without the server's error")
	}

	if err := c.ReopenListChanged(); err != nil {
		t.Fatal(err)
	}
	arrival(t, acks.acked)
	if err := c.ReopenListChanged(); err != nil {
		t.Fatal(err)
	}
	s.AddTool(&mcp.Tool{Name: "new", InputSchema: object()}, capabilityTool)

	arrival(t, tools)
}

func TestReopenListChangedNeedsAListChangedStream(t *testing.T) {
	t.Parallel()
	c := connectRaw(t, changing())

	if err := c.ReopenListChanged(); !errors.Is(err, client.ErrNoListChangedStream) {
		t.Fatalf("got %v", err)
	}
}

func TestSubscribeFromTheListenEndedHandlerResumesAResourceSubscription(t *testing.T) {
	t.Parallel()
	s := restarting(true)
	updated := make(chan string, 1)
	acks := ackWatcher{acked: make(chan struct{}, 1)}
	var c *client.Client
	ready := make(chan struct{})
	c = connectRaw(t, s, client.WithExtension(acks),
		client.WithResourceUpdated(func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) { updated <- req.Params.URI }),
		client.WithListenEnded(func(ctx context.Context, params *mcp.SubscriptionsListenParams, _ error) {
			<-ready
			_ = c.Subscribe(ctx, params.Notifications.ResourceSubscriptions[0])
		}))
	close(ready)

	if err := c.Subscribe(t.Context(), "test://a"); err != nil {
		t.Fatal(err)
	}
	arrival(t, acks.acked)
	if err := s.ResourceUpdated(t.Context(), &mcp.ResourceUpdatedNotificationParams{URI: "test://a"}); err != nil {
		t.Fatal(err)
	}

	if got := arrival(t, updated); got != "test://a" {
		t.Fatalf("got %q", got)
	}
}
