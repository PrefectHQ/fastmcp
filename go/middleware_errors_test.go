package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// failingMiddleware fails every request but server/discover, with err
// or, when err is nil, with a panic.
type failingMiddleware struct {
	fastmcp.BaseMiddleware
	err error
}

func (m failingMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "server/discover" {
		return next(ctx, method, req)
	}
	if m.err == nil {
		panic("kaboom")
	}
	return nil, m.err
}

// outcome describes what a client got: a tool error's text, or a JSON-RPC
// error's code and message.
func outcome(res *mcp.CallToolResult, err error) string {
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return fmt.Sprintf("%d %s", rpcErr.Code, rpcErr.Message)
	}
	if err != nil {
		return "error " + err.Error()
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	return fmt.Sprintf("isError=%t %s", res.IsError, text.Text)
}

func TestErrorsFromMiddlewareReachTheClientAsPythonSendsThem(t *testing.T) {
	t.Parallel()
	callTool := func(ctx context.Context, cs *mcp.ClientSession) string {
		return outcome(cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo"}))
	}
	readResource := func(ctx context.Context, cs *mcp.ClientSession) string {
		_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///readme"})
		return outcome(nil, err)
	}
	getPrompt := func(ctx context.Context, cs *mcp.ClientSession) string {
		_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet"})
		return outcome(nil, err)
	}
	denied := fastmcp.Errorf("denied")
	tests := []struct {
		name string
		err  error
		mask bool
		send func(context.Context, *mcp.ClientSession) string
		want string
	}{
		{"a tool call's *Error is a tool error", denied, false, callTool, "isError=true denied"},
		{"a wrapped *Error shows its wrapping", fmt.Errorf("checking: %w", denied), false, callTool, "isError=true checking: denied"},
		{"masking shows only the *Error", fmt.Errorf("checking: %w", denied), true, callTool, "isError=true denied"},
		{"a JSON-RPC error goes out as it is", &jsonrpc.Error{Code: -32042, Message: "custom"}, true, callTool, "-32042 custom"},
		{"any other error is an internal error", errors.New("boom"), false, callTool, "-32603 boom"},
		{"masking hides any other error", errors.New("boom"), true, callTool, "-32603 Internal server error"},
		{"ErrNotFound on a read is resource not found", fmt.Errorf("gone: %w", fastmcp.ErrNotFound), false, readResource, "-32602 Resource not found: 'file:///readme'"},
		{"a prompt's *Error is an internal error with its message", denied, true, getPrompt, "-32603 denied"},
		{"a panic is an internal error", nil, false, getPrompt, "-32603 fastmcp: the request panicked: kaboom"},
		{"masking hides a panic", nil, true, getPrompt, "-32603 Internal server error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := []fastmcp.ServerOption{
				fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
				fastmcp.WithMiddleware(failingMiddleware{err: tc.err}),
			}
			if tc.mask {
				opts = append(opts, fastmcp.WithMaskErrorDetails())
			}
			cs := connect(t, newStocked(opts...))

			if got := tc.send(t.Context(), cs); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// errorObserver records the error the rest of the chain returned.
type errorObserver struct {
	fastmcp.BaseMiddleware
	journal *journal
}

func (m errorObserver) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	m.journal.add(fmt.Sprint(err))
	return res, err
}

func TestOuterMiddlewareSeesAnInnerErrorBeforeTheClientDoes(t *testing.T) {
	t.Parallel()
	j := &journal{}
	cs := connect(t, newStocked(fastmcp.WithMiddleware(
		errorObserver{journal: j},
		failingMiddleware{err: fastmcp.Errorf("denied")})))

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo"})

	if got := outcome(res, err); got != "isError=true denied" || j.list()[0] != "denied" {
		t.Fatalf("the client got %q, and the outer middleware saw %q", got, j.list())
	}
}

// typeRecorder records the type of every tools/call result it passes on.
type typeRecorder struct {
	fastmcp.BaseMiddleware
	journal *journal
}

func (m typeRecorder) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	m.journal.add(fmt.Sprintf("%T", res))
	return res, err
}

func TestATaskResultPassesThroughOnCallTool(t *testing.T) {
	t.Parallel()
	j := &journal{}
	ext := deferringExtension{ran: make(chan *mcp.CallToolResult, 1)}
	s := fastmcp.New("tasks", withTestStateKey(), fastmcp.WithExtension(ext), fastmcp.WithMiddleware(typeRecorder{journal: j}))
	fastmcp.AddTool(s, "slow", func(context.Context, struct{}) (string, error) { return "ran", nil })
	cs, tee := connectOverHTTP(t, s)

	_, _ = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "slow"})
	<-ext.ran

	if got := j.list(); len(got) != 1 || got[0] != "*fastmcp_test.taskResult" || !strings.Contains(tee.String(), `"task":{"taskId":"t1"}`) {
		t.Fatalf("the middleware saw %q, and the client read %s", got, tee.String())
	}
}

// wrongTypeMiddleware answers resources/read from OnMessage with a tool
// result, which no typed hook further out can pass on.
type wrongTypeMiddleware struct{ fastmcp.BaseMiddleware }

func (wrongTypeMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "resources/read" {
		return &mcp.CallToolResult{}, nil
	}
	return next(ctx, method, req)
}

// emptyMiddleware returns neither a result nor an error from its typed
// hooks.
type emptyMiddleware struct{ fastmcp.BaseMiddleware }

func (emptyMiddleware) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return nil, nil
}

func (emptyMiddleware) OnListTools(context.Context, *mcp.ListToolsRequest, fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	return nil, nil
}

func TestAMissingOrMistypedResultIsAnInternalError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		middleware []fastmcp.Middleware
		send       func(context.Context, *mcp.ClientSession) error
		want       string
	}{
		{
			"a result of another type",
			[]fastmcp.Middleware{fastmcp.BaseMiddleware{}, wrongTypeMiddleware{}},
			func(ctx context.Context, cs *mcp.ClientSession) error {
				_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///readme"})
				return err
			}, "-32603 fastmcp: middleware returned a *mcp.CallToolResult for resources/read, not a *mcp.ReadResourceResult",
		},
		{
			"no tool result",
			[]fastmcp.Middleware{emptyMiddleware{}},
			func(ctx context.Context, cs *mcp.ClientSession) error {
				_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo"})
				return err
			}, "-32603 fastmcp: middleware returned no result for tools/call",
		},
		{
			"no list",
			[]fastmcp.Middleware{emptyMiddleware{}},
			func(ctx context.Context, cs *mcp.ClientSession) error {
				_, err := cs.ListTools(ctx, nil)
				return err
			}, "-32603 fastmcp: middleware returned no result for tools/list",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, newStocked(fastmcp.WithMiddleware(tc.middleware...)))

			if got := outcome(nil, tc.send(t.Context(), cs)); got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// failingProvider serves the tool "remote" and the resource
// "remote://doc", and fails every call and read with err.
type failingProvider struct {
	fastmcp.BaseProvider
	err error
}

func (p failingProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	return nil, req.Params.Name == "remote", p.err
}

func (p failingProvider) ReadResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return nil, req.Params.URI == "remote://doc", p.err
}

func TestErrorsFromProvidersAreTranslatedWithoutMiddleware(t *testing.T) {
	t.Parallel()
	callTool := func(ctx context.Context, cs *mcp.ClientSession) string {
		return outcome(cs.CallTool(ctx, &mcp.CallToolParams{Name: "remote"}))
	}
	readResource := func(ctx context.Context, cs *mcp.ClientSession) string {
		_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "remote://doc"})
		return outcome(nil, err)
	}
	tests := []struct {
		name string
		err  error
		mask bool
		send func(context.Context, *mcp.ClientSession) string
		want string
	}{
		{"an *Error is a tool error", fastmcp.Errorf("upstream refused"), false, callTool, "isError=true upstream refused"},
		{"any other error shows its message", errors.New("upstream down"), false, callTool, "-32603 upstream down"},
		{"masking hides any other error", errors.New("upstream down"), true, callTool, "-32603 Internal server error"},
		{"ErrNotFound is resource not found", fastmcp.ErrNotFound, true, readResource, "-32602 Resource not found: 'remote://doc'"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := []fastmcp.ServerOption{fastmcp.WithLogger(slog.New(slog.DiscardHandler))}
			if tc.mask {
				opts = append(opts, fastmcp.WithMaskErrorDetails())
			}
			s := fastmcp.New("providing", opts...)
			s.AddProvider(failingProvider{err: tc.err})

			if got := tc.send(t.Context(), connect(t, s)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
