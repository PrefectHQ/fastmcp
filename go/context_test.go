package fastmcp_test

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestContextFunctionsDoNothingOutsideARequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fastmcp.Logger(ctx).Error("dropped")
	fastmcp.Progress(ctx, 1, 2, "dropped")
	setErr := fastmcp.SetState(ctx, "k", 1)
	_, stateOK := fastmcp.State[int](ctx, "k")

	if fastmcp.RequestID(ctx) != "" || fastmcp.Headers(ctx) != nil || fastmcp.AllHeaders(ctx) != nil || setErr != nil || stateOK {
		t.Fatalf("got id %q, headers %v, set error %v, state found %v",
			fastmcp.RequestID(ctx), fastmcp.Headers(ctx), setErr, stateOK)
	}
}

// A handler called directly, outside any request, can still log and read
// state; nothing is sent and nothing is found.
func ExampleState() {
	handler := func(ctx context.Context) string {
		fastmcp.Logger(ctx).Info("starting")
		visits, _ := fastmcp.State[int](ctx, "visits")
		return fmt.Sprint("visits so far: ", visits)
	}

	fmt.Println(handler(context.Background()))
	// Output: visits so far: 0
}

// Outside a request, Logger returns a logger that discards every record,
// so a handler can log unconditionally.
func ExampleLogger() {
	ctx := context.Background()
	fastmcp.Logger(ctx).Info("searching", "query", "hello")
	fmt.Println(fastmcp.Logger(ctx).Enabled(ctx, slog.LevelError))
	// Output: false
}
