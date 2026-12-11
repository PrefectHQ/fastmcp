package middleware_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"regexp"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// consoleHandler prints each record's message to standard output, with
// durations replaced so an example's output does not change.
type consoleHandler struct{}

var (
	durationFields = regexp.MustCompile(`(duration_ms(?:=|": ))[0-9.]+`)
	durationTexts  = regexp.MustCompile(`[0-9.]+ms`)
)

func (consoleHandler) Enabled(context.Context, slog.Level) bool { return true }

func (consoleHandler) Handle(_ context.Context, r slog.Record) error {
	fmt.Println(durationTexts.ReplaceAllString(durationFields.ReplaceAllString(r.Message, "${1}<n>"), "<n>ms"))
	return nil
}

func (h consoleHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h consoleHandler) WithGroup(string) slog.Handler { return h }

// printLogsToConsole makes the default logger print messages to standard
// output, and returns the function that restores it. The built-in
// middleware log to the default logger unless given another.
func printLogsToConsole() (restore func()) {
	previous := slog.Default()
	slog.SetDefault(slog.New(consoleHandler{}))
	return func() { slog.SetDefault(previous) }
}

// call connects to s, calls the tool with args, and returns what the client
// sees: the first line of the result's text, or the error.
func call(s *fastmcp.Server, tool string, args map[string]any) string {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	res, err := c.CallTool(ctx, tool, args)
	if err != nil {
		return "error: " + err.Error()
	}
	return firstText(res)
}

// echoRequest returns a tools/call request for the echo tool.
func echoRequest() *mcp.CallToolRequest {
	return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "echo", Arguments: json.RawMessage(`{"text":"hi"}`)}}
}

// echoServer returns a server with an echo tool and the middleware.
func echoServer(middleware ...fastmcp.Middleware) *fastmcp.Server {
	s := fastmcp.New("example", fastmcp.WithMiddleware(middleware...))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) {
		return "echo " + in.Text, nil
	})
	return s
}

// passThrough is a next that prints its method and returns no result.
func passThrough(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
	fmt.Println("next ran for", method)
	return nil, nil
}

// nextReturns returns a CallNext that returns res.
func nextReturns[Req, Res any](res Res) fastmcp.CallNext[Req, Res] {
	return func(context.Context, Req) (Res, error) { return res, nil }
}
