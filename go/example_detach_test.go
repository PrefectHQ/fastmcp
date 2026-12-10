package fastmcp_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// printProgress is a RequestSink Progress function that prints each call.
func printProgress(_ context.Context, progress, total float64, message string) {
	fmt.Printf("progress %v/%v %s\n", progress, total, message)
}

func ExampleDetach() {
	// A task runner keeps a snapshot of the request that started the
	// task, then runs the task later from it.
	snap := fastmcp.RequestSnapshot{ID: "42", Header: http.Header{"X-Tenant": {"acme"}}}
	sink := fastmcp.RequestSink{Progress: printProgress}
	ctx := fastmcp.Detach(context.Background(), snap, sink)

	fmt.Println(fastmcp.RequestID(ctx), fastmcp.Headers(ctx).Get("X-Tenant"))
	fastmcp.Progress(ctx, 1, 2, "halfway")
	// Output:
	// 42 acme
	// progress 1/2 halfway
}

func ExampleSnapshot() {
	_, ok := fastmcp.Snapshot(context.Background())
	fmt.Println(ok)

	ctx := fastmcp.Detach(context.Background(), fastmcp.RequestSnapshot{ID: "7"}, fastmcp.RequestSink{})
	snap, ok := fastmcp.Snapshot(ctx)
	fmt.Println(snap.ID, ok)
	// Output:
	// false
	// 7 true
}

func ExampleRequestSnapshot() {
	snap := fastmcp.RequestSnapshot{ID: "7", Header: http.Header{"X-Tenant": {"acme"}}}

	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})
	fmt.Println(fastmcp.Headers(ctx))
	// Output: map[X-Tenant:[acme]]
}

func ExampleRequestSink() {
	logs := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
	sink := fastmcp.RequestSink{Log: logs}

	ctx := fastmcp.Detach(context.Background(), fastmcp.RequestSnapshot{}, sink)
	fastmcp.Logger(ctx).Info("task running", "step", 1)
	// Output: level=INFO msg="task running" step=1
}
