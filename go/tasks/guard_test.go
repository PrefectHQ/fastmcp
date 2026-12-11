package tasks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// panicky is a provider whose tool "boom" panics.
type panicky struct{ fastmcp.BaseProvider }

func (panicky) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "boom", InputSchema: map[string]any{"type": "object"}}}, nil
}

func (panicky) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "boom" {
		return nil, false, nil
	}
	panic("provider boom")
}

// addPanics adds "boom" from a provider and "sdkboom" straight to the
// SDK server, the tools no handler wrapper recovers.
func addPanics(s *fastmcp.Server) {
	s.AddProvider(panicky{})
	mcp.AddTool(s.MCP(), &mcp.Tool{Name: "sdkboom"}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		panic("sdk boom")
	})
}

func TestATaskWhoseToolPanicsFailsAsTheCallWouldHave(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		tool, want string
		opts       []fastmcp.ServerOption
	}{
		"provider":        {"boom", "fastmcp: the request panicked: provider boom", nil},
		"sdk":             {"sdkboom", "fastmcp: the request panicked: sdk boom", nil},
		"masked provider": {"boom", "Internal server error", []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs syncBuffer
			opts := append([]fastmcp.ServerOption{
				fastmcp.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
				fastmcp.WithExtension(tasks.New(tasks.Tool("boom", tasks.Optional), tasks.Tool("sdkboom", tasks.Optional))),
			}, tc.opts...)
			s := fastmcp.New("panics", opts...)
			addPanics(s)
			if err := s.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
			c := fastmcptest.Connect(t, s)
			task, err := c.CallToolTask(t.Context(), tc.tool, nil)
			if err != nil {
				t.Fatal(err)
			}

			got, err := task.Wait(t.Context(), "")

			if err != nil || got.Status != "failed" || got.Error.Code != jsonrpc.CodeInternalError || got.Error.Message != tc.want {
				t.Fatalf("got %+v, %v", got, err)
			}
			if log := logs.String(); !strings.Contains(log, `msg="fastmcp: a request panicked"`) || !strings.Contains(log, "runtime/debug.Stack") {
				t.Fatalf("logged %q", log)
			}
		})
	}
}

// syncBuffer is a buffer that a logger on another goroutine writes to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// addGuarded adds "secret" and "plain", which only a caller with the
// admin scope sees, and "sum".
func addGuarded(s *fastmcp.Server) {
	admin := fastmcp.Authorize(fastmcp.RequireScopes("admin"))
	fastmcp.AddTool(s, "secret", func(context.Context, none) (string, error) { return "ran", nil }, admin)
	fastmcp.AddTool(s, "plain", func(context.Context, none) (string, error) { return "ran", nil }, admin)
	addSum(s)
}

// guardedClient connects to a server with ext and addGuarded's tools over
// HTTP, as a caller without the admin scope, and declares the tasks
// extension when declare is true.
func guardedClient(t *testing.T, ext *tasks.Extension, declare bool) *mcp.ClientSession {
	t.Helper()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"user": {ClientID: "app", Subject: "user"}}}
	s := fastmcp.New("guarded", fastmcp.WithExtension(ext), fastmcp.WithAuth(verifier),
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	addGuarded(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	caps := &mcp.ClientCapabilities{}
	if declare {
		caps.AddExtension(tasks.ExtensionID, nil)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "raw", Version: "0"}, &mcp.ClientOptions{Capabilities: caps})
	transport := &mcp.StreamableClientTransport{
		Endpoint:   httptestServer(t, s).URL,
		HTTPClient: &http.Client{Transport: headerTransport{"Authorization", "Bearer user"}},
	}
	cs, err := c.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestACallThatCannotRunGetsTheErrorItWouldGetWithoutTasks(t *testing.T) {
	t.Parallel()
	ext := tasks.New(
		tasks.Tool("secret", tasks.Required),
		tasks.Tool("ghost", tasks.Required),
		tasks.Tool("sum", tasks.Required),
	)
	cs := guardedClient(t, ext, true)
	cases := map[string]struct {
		tool, args, want string
	}{
		"hidden":           {"secret", `{}`, `unknown tool "secret"`},
		"hidden, no mode":  {"plain", `{}`, `unknown tool "plain"`},
		"configured, none": {"ghost", `{}`, `unknown tool "ghost"`},
		"bad argument":     {"sum", `{"a":"x"}`, `invalid arguments: "a" must be an integer, not a string`},
		"not an object":    {"sum", `[1]`, "invalid arguments: the arguments must be an object, not an array"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(tc.args)})

			got := ""
			if err != nil {
				got = err.Error()
			} else if call, ok := any(res).(*mcp.CallToolResult); ok && call.IsError {
				got = text(t, call)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q (%+v), want %q", got, res, tc.want)
			}
		})
	}
}

func TestAHiddenRequiredToolLooksUnknownToAClientWithoutTheExtension(t *testing.T) {
	t.Parallel()
	cs := guardedClient(t, tasks.New(tasks.Tool("secret", tasks.Required)), false)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}})

	if err == nil || !strings.Contains(err.Error(), `unknown tool "secret"`) {
		t.Fatalf("got %v", err)
	}
}

func TestTasksBeyondTheLimitsAreRefused(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opt  tasks.Option
		want string
	}{
		"per caller": {tasks.MaxTasksPerCaller(2), "Too many background tasks for this caller: it holds 2"},
		"in total":   {tasks.MaxTasks(2), "Too many background tasks on this server: it holds 2"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBlocker()
			ext := tasks.New(tc.opt, tasks.Concurrency(1), tasks.Tool("block", tasks.Optional))
			c := fastmcptest.Connect(t, serve(t, ext, b.add))
			startBlock(t, c, b)
			// The second waits for the slot, and counts too.
			if _, err := c.CallToolTask(t.Context(), "block", nil); err != nil {
				t.Fatal(err)
			}

			_, err := c.CallToolTask(t.Context(), "block", nil)

			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Code != -32000 || !strings.Contains(rpcErr.Message, tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
