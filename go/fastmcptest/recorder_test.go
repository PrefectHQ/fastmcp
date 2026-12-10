package fastmcptest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// chattyTool logs through the SDK's logging path and reports progress
// against the request's token, then returns.
func chattyTool(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	err := errors.Join(
		req.Session.Log(ctx, &mcp.LoggingMessageParams{Level: "info", Data: "searching"}), //nolint:staticcheck // SA1019: the logging path under test
		req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: req.Params.GetProgressToken(), Progress: 1, Total: 2, Message: "half",
		}),
	)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, err
}

func chattyServer() *fastmcp.Server {
	s := fastmcp.New("chatty")
	s.MCP().AddTool(&mcp.Tool{Name: "search", InputSchema: &jsonschema.Schema{Type: "object"}}, chattyTool)
	return s
}

func TestRecorderCollectsLogsAndProgress(t *testing.T) {
	t.Parallel()
	r := fastmcptest.NewRecorder()
	c := fastmcptest.Connect(t, chattyServer(), r.Options()...)

	if _, err := c.CallTool(t.Context(), "search", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(t.Context(), 2); err != nil {
		t.Fatal(err)
	}

	logs, progress := r.Logs(), r.Progress()
	if len(logs) != 1 || logs[0].Level != "info" || logs[0].Data != "searching" {
		t.Fatalf("logs %+v", logs)
	}
	if len(progress) != 1 || progress[0].Message != "half" || progress[0].Total != 2 {
		t.Fatalf("progress %+v", progress)
	}
}

func TestRecorderGetsNoLogsWithoutTheLogOption(t *testing.T) {
	t.Parallel()
	r := fastmcptest.NewRecorder()
	// Only the progress option, so the client names no log level.
	c := fastmcptest.Connect(t, chattyServer(), r.Options()[1])

	if _, err := c.CallTool(t.Context(), "search", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(t.Context(), 1); err != nil {
		t.Fatal(err)
	}

	if logs := r.Logs(); len(logs) != 0 {
		t.Fatalf("logs %+v", logs)
	}
}

func TestRecorderWaitStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	r := fastmcptest.NewRecorder()
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("gave up")
	cancel(cause)

	err := r.Wait(ctx, 1)

	if !errors.Is(err, cause) || err.Error() != "fastmcptest: 0 of 1 notifications arrived: gave up" {
		t.Fatalf("got %v", err)
	}
}

func TestRecorderWaitWakesForEachNotification(t *testing.T) {
	t.Parallel()
	r := fastmcptest.NewRecorder()
	c := fastmcptest.Connect(t, chattyServer(), r.Options()...)
	waited := make(chan error, 1)
	go func() { waited <- r.Wait(t.Context(), 4) }()

	for range 2 {
		if _, err := c.CallTool(t.Context(), "search", nil); err != nil {
			t.Fatal(err)
		}
	}

	if err := <-waited; err != nil {
		t.Fatal(err)
	}
}
