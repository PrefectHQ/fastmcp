package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// A logged is one record that a logCapture received.
type logged struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// logCapture is a slog handler that keeps the records it receives.
type logCapture struct {
	mu      sync.Mutex
	records []logged
}

// newLogCapture returns a logger that writes to the capture it returns.
func newLogCapture() (*slog.Logger, *logCapture) {
	c := &logCapture{}
	return slog.New(c), c
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, logged{level: r.Level, msg: r.Message, attrs: attrs})
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c *logCapture) WithGroup(string) slog.Handler { return c }

// all returns the records received so far.
func (c *logCapture) all() []logged {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]logged(nil), c.records...)
}

// messages returns the messages received so far.
func (c *logCapture) messages() []string {
	var out []string
	for _, r := range c.all() {
		out = append(out, r.msg)
	}
	return out
}

// text returns the messages received so far, one to a line.
func (c *logCapture) text() string { return strings.Join(c.messages(), "\n") }

// maskedContext returns a context from inside a request to a server that
// masks error details, as a middleware's hooks get it.
func maskedContext(t *testing.T) context.Context {
	t.Helper()
	var ctx context.Context
	s := fastmcp.New("masked", fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "ctx", func(c context.Context, _ struct{}) (string, error) {
		ctx = context.WithoutCancel(c)
		return "", nil
	})
	if _, err := fastmcptest.Connect(t, s).CallTool(t.Context(), "ctx", nil); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// errSecret is the error the "leaky" tool fails with. Its text is the
// kind of detail that masking exists to hide.
var errSecret = errors.New("connect to db.internal:5432 as admin with password hunter2")

type echoIn struct {
	Text string `json:"text,omitempty"`
}

type sizeIn struct {
	Length int `json:"length"`
}

type structuredOut struct {
	Value int `json:"value"`
}

// newServer returns a server with the tools, resource, and prompt the
// tests use, and the middleware given.
func newServer(opts []fastmcp.ServerOption, middleware ...fastmcp.Middleware) *fastmcp.Server {
	opts = append([]fastmcp.ServerOption{
		fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))),
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithMiddleware(middleware...),
	}, opts...)
	s := fastmcp.New("tested", opts...)
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) {
		return "echo " + in.Text, nil
	})
	fastmcp.AddTool(s, "leaky", func(context.Context, struct{}) (string, error) {
		return "", fmt.Errorf("lookup failed: %w", errSecret)
	})
	fastmcp.AddTool(s, "polite", func(context.Context, struct{}) (string, error) {
		return "", fastmcp.Errorf("the quantity must be positive")
	})
	fastmcp.AddTool(s, "text", func(_ context.Context, in sizeIn) (string, error) {
		return strings.Repeat("x", in.Length), nil
	})
	fastmcp.AddTool(s, "structured", func(context.Context, struct{}) (structuredOut, error) {
		return structuredOut{Value: 7}, nil
	})
	fastmcp.AddResource(s, "file:///readme", func(context.Context) (string, error) { return "read me", nil })
	fastmcp.AddResource(s, "file:///leaky", func(context.Context) (string, error) { return "", errSecret })
	fastmcp.AddPrompt(s, "greet", func(context.Context, struct{}) (string, error) { return "hello", nil })
	return s
}

// connect returns a client connected to newServer's server.
func connect(t *testing.T, opts []fastmcp.ServerOption, middleware ...fastmcp.Middleware) *client.Client {
	t.Helper()
	return fastmcptest.Connect(t, newServer(opts, middleware...))
}

// request returns a tools/call request for a tool and a JSON argument
// object.
func request(name, arguments string) *mcp.CallToolRequest {
	params := &mcp.CallToolParamsRaw{Name: name}
	if arguments != "" {
		params.Arguments = json.RawMessage(arguments)
	}
	return &mcp.CallToolRequest{Params: params}
}

// failWith returns a handler that fails with err.
func failWith(err error) mcp.MethodHandler {
	return func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, err }
}

// succeed is a handler that returns an empty tool result.
func succeed(context.Context, string, mcp.Request) (mcp.Result, error) {
	return &mcp.CallToolResult{}, nil
}

// connectTo connects a client to s in memory.
func connectTo(t *testing.T, s *fastmcp.Server) *client.Client {
	t.Helper()
	return fastmcptest.Connect(t, s)
}

// firstText returns the text of the first content block of a tool result,
// or "" when res is not a tool result or has no text.
func firstText(res mcp.Result) string {
	result, ok := res.(*mcp.CallToolResult)
	if !ok || len(result.Content) == 0 {
		return ""
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return ""
	}
	return text.Text
}

// toolName returns the tool a tools/call request names.
func toolName(req mcp.Request) string {
	call, ok := req.(*mcp.CallToolRequest)
	if !ok {
		return ""
	}
	return call.Params.Name
}
