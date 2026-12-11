package fastmcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// journal records what extensions do, in order, across goroutines.
type journal struct {
	mu      sync.Mutex
	entries []string
}

func (j *journal) add(entry string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = append(j.entries, entry)
}

func (j *journal) list() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.entries)
}

// recordingExtension records its lifespan and its interceptor in a journal,
// and fails to start or stop when told to.
type recordingExtension struct {
	fastmcp.BaseExtension
	id        string
	settings  map[string]any
	methods   []fastmcp.Method
	journal   *journal
	startErr  error
	stopErr   error
	intercept bool
}

func (e recordingExtension) Identifier() string        { return e.id }
func (e recordingExtension) Settings() map[string]any  { return e.settings }
func (e recordingExtension) Methods() []fastmcp.Method { return e.methods }

func (e recordingExtension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	if !e.intercept {
		return e.BaseExtension.InterceptToolCall(ctx, req, next)
	}
	e.journal.add(e.id + " before")
	res, err := next(ctx, req)
	e.journal.add(e.id + " after")
	return res, err
}

func (e recordingExtension) Start(context.Context) error {
	e.journal.add("start " + e.id)
	return e.startErr
}

func (e recordingExtension) Stop(context.Context) error {
	e.journal.add("stop " + e.id)
	return e.stopErr
}

type echoParams struct {
	mcp.ParamsBase
	Text string `json:"text"`
}

type echoResult struct {
	mcp.ResultBase
	Text string `json:"text"`
}

func TestExtensionSettingsAreAdvertised(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("ext",
		fastmcp.WithExtension(recordingExtension{id: "com.example/plain"}),
		fastmcp.WithExtension(recordingExtension{id: "com.example/set", settings: map[string]any{"mode": "fast"}}))

	got := connect(t, s).InitializeResult().Capabilities.Extensions

	want := map[string]any{"com.example/plain": map[string]any{}, "com.example/set": map[string]any{"mode": "fast"}}
	if !jsonEqual(t, got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestACustomMethodReachesItsHandlerWithTheRequest(t *testing.T) {
	t.Parallel()
	echo := fastmcp.CustomMethod("example/echo", func(ctx context.Context, p *echoParams) (*echoResult, error) {
		return &echoResult{Text: p.Text + " " + fastmcp.RequestID(ctx)}, nil
	})
	s := fastmcp.New("ext", fastmcp.WithExtension(recordingExtension{id: "com.example/echo", methods: []fastmcp.Method{echo}}))
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*echoParams, *echoResult](c, "example/echo"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := mcp.CallCustomMethod[*echoParams, *echoResult](t.Context(), cs, "example/echo", &echoParams{Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(res.Text, "hi ") || res.Text == "hi " {
		t.Fatalf("got %q", res.Text)
	}
}

func TestBadExtensionsPanicInNew(t *testing.T) {
	t.Parallel()
	echo := fastmcp.CustomMethod("example/echo", func(context.Context, *echoParams) (*echoResult, error) { return nil, nil })
	shadow := fastmcp.CustomMethod("tools/list", func(context.Context, *echoParams) (*echoResult, error) { return nil, nil })
	cases := map[string]struct {
		opts []fastmcp.ServerOption
		want string
	}{
		"empty identifier": {
			[]fastmcp.ServerOption{fastmcp.WithExtension(recordingExtension{})},
			"identifier is empty",
		},
		"repeated identifier": {
			[]fastmcp.ServerOption{
				fastmcp.WithExtension(recordingExtension{id: "com.example/a"}),
				fastmcp.WithExtension(recordingExtension{id: "com.example/a"}),
			},
			`"com.example/a" is already registered`,
		},
		"repeated method": {
			[]fastmcp.ServerOption{
				fastmcp.WithExtension(recordingExtension{id: "com.example/a", methods: []fastmcp.Method{echo}}),
				fastmcp.WithExtension(recordingExtension{id: "com.example/b", methods: []fastmcp.Method{echo}}),
			},
			`which extension "com.example/a" already serves`,
		},
		"standard method": {
			[]fastmcp.ServerOption{fastmcp.WithExtension(recordingExtension{id: "com.example/a", methods: []fastmcp.Method{shadow}})},
			"shadows a standard MCP method",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := panicMessage(func() { fastmcp.New("bad", tc.opts...) })

			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// panicMessage returns what fn panics with, or "" when it returns.
func panicMessage(fn func()) (msg string) {
	defer func() {
		if p := recover(); p != nil {
			msg, _ = p.(string)
		}
	}()
	fn()
	return ""
}

func TestInterceptorsWrapToolCallsFirstRegisteredOutermost(t *testing.T) {
	t.Parallel()
	var j journal
	s := fastmcp.New("ext",
		fastmcp.WithExtension(recordingExtension{id: "outer", journal: &j, intercept: true}),
		fastmcp.WithExtension(recordingExtension{id: "inner", journal: &j, intercept: true}))
	fastmcp.AddTool(s, "work", func(context.Context, struct{}) (string, error) {
		j.add("tool")
		return "done", nil
	})

	if _, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "work"}); err != nil {
		t.Fatal(err)
	}

	want := []string{"outer before", "inner before", "tool", "inner after", "outer after"}
	if got := j.list(); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

// taskResult is a tools/call result of a type the SDK does not know, as a
// task extension returns.
type taskResult struct {
	mcp.ResultBase
	Task map[string]string `json:"task"`
}

// deferringExtension answers every tools/call with a task result, and runs
// the tool later from a detached context.
type deferringExtension struct {
	fastmcp.BaseExtension
	ran chan *mcp.CallToolResult
}

func (deferringExtension) Identifier() string { return "com.example/defer" }

func (e deferringExtension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	snap, _ := fastmcp.Snapshot(ctx)
	detached := fastmcp.Detach(context.WithoutCancel(ctx), snap, fastmcp.RequestSink{})
	go func() {
		res, _ := next(detached, req)
		ran, _ := res.(*mcp.CallToolResult)
		e.ran <- ran
	}()
	return &taskResult{Task: map[string]string{"taskId": "t1"}}, nil
}

// bodyTee records the body of every HTTP response a client reads.
type bodyTee struct {
	base   http.RoundTripper
	mu     sync.Mutex
	bodies strings.Builder
}

func (b *bodyTee) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := b.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	b.mu.Lock()
	b.bodies.Write(data)
	b.mu.Unlock()
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, err
}

func (b *bodyTee) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bodies.String()
}

func TestAnInterceptorReturnsItsOwnResultAndRunsTheToolLater(t *testing.T) {
	t.Parallel()
	ext := deferringExtension{ran: make(chan *mcp.CallToolResult, 1)}
	s := fastmcp.New("ext", fastmcp.WithExtension(ext), withTestStateKey())
	fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
		return "ran for " + fastmcp.RequestID(ctx), nil
	})
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	tee := &bodyTee{base: ownTransport(t)}
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: web.URL, HTTPClient: &http.Client{Transport: tee}}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "slow"}); err != nil {
		t.Fatal(err)
	}
	ran := <-ext.ran

	text, _ := ran.Content[0].(*mcp.TextContent)
	if !strings.Contains(tee.String(), `"task":{"taskId":"t1"}`) || text.Text == "ran for " {
		t.Fatalf("got body %s and tool text %q", tee.String(), text.Text)
	}
}

// jsonEqual reports whether got and want marshal to the same JSON.
func jsonEqual(t *testing.T, got, want any) bool {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(g, w)
}
