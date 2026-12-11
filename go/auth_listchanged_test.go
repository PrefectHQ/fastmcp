package fastmcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// listChangesSent signals each time s has finished sending, or not
// sending, a list-changed notification to a listener.
func listChangesSent(s *fastmcp.Server) <-chan string {
	sent := make(chan string, 16)
	s.MCP().AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if strings.HasSuffix(method, "/list_changed") {
				sent <- method
			}
			return res, err
		}
	})
	return sent
}

// listenAs serves s over HTTP with scopeTokens, connects as token, and
// returns the list changes the client hears, once it listens for them.
func listenAs(t *testing.T, s *fastmcp.Server, token string) <-chan string {
	t.Helper()
	acked := listenAcks(s)
	srv := httptest.NewServer(s.Handler(fastmcp.Auth(scopeTokens{})))
	t.Cleanup(srv.Close)
	heard := make(chan string, 16)
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, &mcp.ClientOptions{
		ToolListChangedHandler:     func(context.Context, *mcp.ToolListChangedRequest) { heard <- "tools" },
		PromptListChangedHandler:   func(context.Context, *mcp.PromptListChangedRequest) { heard <- "prompts" },
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) { heard <- "resources" },
	})
	transport := &mcp.StreamableClientTransport{
		Endpoint: srv.URL, MaxRetries: -1, HTTPClient: &http.Client{Transport: withToken{token, ownTransport(t)}},
	}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	<-acked
	return heard
}

// TestAListenerHearsOnlyOfChangesItCanSee adds a tool, then a prompt
// anyone may see. Notifications on one listen stream arrive in order, so
// the first the client hears shows whether it heard of the tool.
func TestAListenerHearsOnlyOfChangesItCanSee(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		token string
		tool  func(*fastmcp.Server)
		want  string
	}{
		"a tool it may not see": {"read", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "secret", hello, needsAdmin)
		}, "prompts"},
		"a tool middleware hides": {"read", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "secret", hello, fastmcp.Tags("admin"))
		}, "prompts"},
		"a tool it may see": {"admin", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "secret", hello, needsAdmin)
		}, "tools"},
		"removing a tool it may not see": {"read", func(s *fastmcp.Server) {
			s.RemoveTool("guarded")
		}, "prompts"},
		"a template it may not see": {"read", func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "secret://{id}", helloTemplate, needsAdmin)
		}, "prompts"},
		"a template it may see": {"admin", func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "secret://{id}", helloTemplate, needsAdmin)
		}, "resources"},
		"replacing a tool it may not see": {"read", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "guarded", hello, needsAdmin)
		}, "prompts"},
		"replacing a tool it may see with the same one": {"admin", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "guarded", hello, needsAdmin)
		}, "tools"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("listening", withTestStateKey(), quiet(),
				fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin"))))
			fastmcp.AddTool(s, "guarded", hello, needsAdmin)
			sent := listChangesSent(s)
			heard := listenAs(t, s, c.token)

			c.tool(s)
			<-sent
			fastmcp.AddPrompt(s, "public", helloPrompt)
			<-sent

			if got := <-heard; got != c.want {
				t.Fatalf("heard %q first", got)
			}
		})
	}
}

// TestAListenerOverStdioHearsOfEveryChange adds a guarded tool, then a
// prompt, on each transport. Over stdio every check passes, so the client
// hears of the tool first; in memory and over HTTP without a token, the
// checks deny it, so the client hears only of the prompt.
func TestAListenerOverStdioHearsOfEveryChange(t *testing.T) {
	t.Parallel()
	want := map[string]string{"memory": "prompts", "stdio": "tools", "http": "prompts"}
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("listening", withTestStateKey(), quiet())
			sent := listChangesSent(s)
			acked := listenAcks(s)
			heard := make(chan string, 16)
			tr.Connect(t, s,
				client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) { heard <- "tools" }),
				client.WithPromptListChanged(func(context.Context, *mcp.PromptListChangedRequest) { heard <- "prompts" }))
			<-acked

			fastmcp.AddTool(s, "secret", hello, needsAdmin)
			<-sent
			fastmcp.AddPrompt(s, "public", helloPrompt)
			<-sent

			if got := <-heard; got != want[tr.Name] {
				t.Fatalf("heard %q first", got)
			}
		})
	}
}

// failingToolLists fails every tools/list request that reaches it.
type failingToolLists struct{ fastmcp.BaseMiddleware }

func (failingToolLists) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "tools/list" {
		return nil, errors.New("listing failed")
	}
	return next(ctx, method, req)
}

// TestAListenerWhoseListFailsHearsNothingOfIt adds a tool while every
// tools/list fails, then a prompt. The listener's tool list fails the same
// way before and after, so it hears only of the prompt.
func TestAListenerWhoseListFailsHearsNothingOfIt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("listening", withTestStateKey(), quiet(), fastmcp.WithMiddleware(failingToolLists{}))
	sent := listChangesSent(s)
	heard := listenAs(t, s, "admin")

	fastmcp.AddTool(s, "secret", hello, needsAdmin)
	<-sent
	fastmcp.AddPrompt(s, "public", helloPrompt)
	<-sent

	if got := <-heard; got != "prompts" {
		t.Fatalf("heard %q first", got)
	}
}

func TestNotifyToolsChangedReachesEveryListener(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("listening", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "secret", hello, needsAdmin)
	heard := listenAs(t, s, "read")

	s.NotifyToolsChanged()

	if got := <-heard; got != "tools" {
		t.Fatalf("heard %q", got)
	}
}

// TestAListenWithoutNotificationsGetsTheSDKsError sends a
// subscriptions/listen that names no notifications, which the SDK refuses
// once the server has seen it.
func TestAListenWithoutNotificationsGetsTheSDKsError(t *testing.T) {
	t.Parallel()
	c := memoryConn(t, fastmcp.New("listening", withTestStateKey(), quiet()))

	c.send(t, rawCall(1, "subscriptions/listen", map[string]any{}))

	msgs := c.untilResponse(t, 1)
	if got := msgs[len(msgs)-1]; !strings.Contains(got, "missing required 'notifications' field") {
		t.Fatalf("got %s", got)
	}
}

// TestAListenerHearsOnlyOfChangesItCanSeeInAMountedServer adds a tool to a
// mounted server, which forwards the change to the parent, and then a
// prompt anyone may see to the parent.
func TestAListenerHearsOnlyOfChangesItCanSeeInAMountedServer(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		token string
		guard mountGuard
		want  string
	}{
		"a tool its checks hide":               {"read", mountGuards["the child's checks"], "prompts"},
		"a tool the parent's middleware hides": {"read", mountGuards["the parent's middleware"], "prompts"},
		"a tool it may see":                    {"admin", mountGuards["the child's checks"], "tools"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := fastmcp.New("child", withTestStateKey(), quiet())
			s := fastmcp.New("parent", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, c.guard.parent...)...)
			s.Mount(child, fastmcp.WithNamespace("c"))
			sent := listChangesSent(s)
			heard := listenAs(t, s, c.token)

			fastmcp.AddTool(child, "secret", hello, c.guard.secret)
			<-sent
			fastmcp.AddPrompt(s, "public", helloPrompt)
			<-sent

			if got := <-heard; got != c.want {
				t.Fatalf("heard %q first", got)
			}
		})
	}
}
