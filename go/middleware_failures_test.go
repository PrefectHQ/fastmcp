package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

var errConnRefused = errors.New("connection refused")

// newFailing serves a tool, a resource, a template, and a prompt that
// each fail with err, or panic when err is nil.
func newFailing(err error, opts ...fastmcp.ServerOption) *fastmcp.Server {
	fail := func() error {
		if err == nil {
			panic("kaboom")
		}
		return err
	}
	opts = append([]fastmcp.ServerOption{withTestStateKey(), fastmcp.WithLogger(slog.New(slog.DiscardHandler))}, opts...)
	s := fastmcp.New("failing", opts...)
	fastmcp.AddTool(s, "fail", func(context.Context, struct{}) (string, error) { return "", fail() })
	fastmcp.AddResource(s, "file:///fail", func(context.Context) (string, error) { return "", fail() })
	fastmcp.AddResourceTemplate(s, "file:///fail/{name}", func(context.Context, docName) (string, error) { return "", fail() })
	fastmcp.AddPrompt(s, "fail", func(context.Context, struct{}) (string, error) { return "", fail() })
	return s
}

// causeObserver records, for each failed request, whether the error the
// rest of the chain returned reaches errConnRefused, and its message.
type causeObserver struct {
	fastmcp.BaseMiddleware
	journal *journal
}

func (m causeObserver) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	if err != nil {
		m.journal.add(fmt.Sprintf("%s refused=%t %s", method, errors.Is(err, errConnRefused), err))
	}
	return res, err
}

func TestMiddlewareSeesAComponentsFailureWithItsCause(t *testing.T) {
	t.Parallel()
	callTool := func(ctx context.Context, cs *mcp.ClientSession) {
		_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "fail"})
	}
	readResource := func(uri string) func(context.Context, *mcp.ClientSession) {
		return func(ctx context.Context, cs *mcp.ClientSession) {
			_, _ = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		}
	}
	getPrompt := func(ctx context.Context, cs *mcp.ClientSession) {
		_, _ = cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "fail"})
	}
	upstream := fmt.Errorf("upstream: %w", errConnRefused)
	tests := []struct {
		name string
		err  error
		mask bool
		send func(context.Context, *mcp.ClientSession)
		want string
	}{
		{"a tool's error", upstream, false, callTool, "tools/call refused=true upstream: connection refused"},
		{"a masked tool's error", upstream, true, callTool, "tools/call refused=true upstream: connection refused"},
		{"a tool's panic", nil, true, callTool, "tools/call refused=false fastmcp: the handler panicked: kaboom"},
		{"a resource's error", upstream, true, readResource("file:///fail"), "resources/read refused=true upstream: connection refused"},
		{"a template's error", upstream, true, readResource("file:///fail/x"), "resources/read refused=true upstream: connection refused"},
		{"a resource's ErrNotFound", fastmcp.ErrNotFound, true, readResource("file:///fail"), "resources/read refused=false not found"},
		{"a prompt's error", upstream, true, getPrompt, "prompts/get refused=true upstream: connection refused"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j := &journal{}
			opts := []fastmcp.ServerOption{fastmcp.WithMiddleware(causeObserver{journal: j})}
			if tc.mask {
				opts = append(opts, fastmcp.WithMaskErrorDetails())
			}

			tc.send(t.Context(), connect(t, newFailing(tc.err, opts...)))

			if got := j.list(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("the middleware saw %q", got)
			}
		})
	}
}

func TestAFailedToolReachesTheClientMaskedOnce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		mask bool
		want string
	}{
		{"an error", errConnRefused, false, "isError=true Error calling tool 'fail': connection refused"},
		{"a masked error", errConnRefused, true, "isError=true Error calling tool 'fail'"},
		{"a masked *Error", fmt.Errorf("checking: %w", fastmcp.Errorf("denied")), true, "isError=true denied"},
		{"a masked panic", nil, true, "isError=true Error calling tool 'fail'"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := []fastmcp.ServerOption{fastmcp.WithMiddleware(causeObserver{journal: &journal{}})}
			if tc.mask {
				opts = append(opts, fastmcp.WithMaskErrorDetails())
			}
			cs := connect(t, newFailing(tc.err, opts...))

			if got := outcome(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "fail"})); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// retryOnce calls a failed tool a second time when its error reaches
// errConnRefused, as a retry middleware does.
type retryOnce struct{ fastmcp.BaseMiddleware }

func (retryOnce) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	if errors.Is(err, errConnRefused) {
		return next(ctx, req)
	}
	return res, err
}

func TestMiddlewareCanRetryAFailedTool(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	s := fastmcp.New("flaky", fastmcp.WithMaskErrorDetails(), fastmcp.WithMiddleware(retryOnce{}))
	fastmcp.AddTool(s, "flaky", func(context.Context, struct{}) (string, error) {
		if calls.Add(1) == 1 {
			return "", errConnRefused
		}
		return "worked", nil
	})

	got := outcome(connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "flaky"}))

	if got != "isError=false worked" || calls.Load() != 2 {
		t.Fatalf("got %q after %d calls", got, calls.Load())
	}
}

func TestADetachedToolCallStillGetsAToolError(t *testing.T) {
	t.Parallel()
	ext := deferringExtension{ran: make(chan *mcp.CallToolResult, 1)}
	s := newFailing(errConnRefused, fastmcp.WithMaskErrorDetails(), fastmcp.WithExtension(ext))

	if _, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "fail"}); err != nil {
		t.Fatal(err)
	}

	if got := outcome(<-ext.ran, nil); got != "isError=true Error calling tool 'fail'" {
		t.Fatalf("got %q", got)
	}
}
