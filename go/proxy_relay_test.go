package fastmcp_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type proxyNone struct{}

// chattyServer has a tool that reports progress and logs before it
// returns, and one that asks for approval.
func chattyServer() *fastmcp.Server {
	s := fastmcp.New("chatty")
	fastmcp.AddTool(s, "work", func(ctx context.Context, _ proxyNone) (string, error) {
		fastmcp.Progress(ctx, 1, 2, "half")
		fastmcp.LoggerNamed(ctx, "worker").Info("working")
		fastmcp.Progress(ctx, 2, 2, "done")
		return "worked", nil
	})
	fastmcp.AddTool(s, "deploy", deploy)
	return s
}

func TestAProxyForwardsTheBackendsProgressAndLogs(t *testing.T) {
	t.Parallel()
	for name, target := range proxyTargets(t, chattyServer()) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := fastmcptest.NewRecorder()
			c := fastmcptest.Connect(t, fastmcp.NewProxy("proxy", target), rec.Options()...)
			if _, err := c.CallTool(t.Context(), "work", nil); err != nil {
				t.Fatal(err)
			}
			if err := rec.Wait(t.Context(), 3); err != nil {
				t.Fatal(err)
			}
			var progress []string
			for _, p := range rec.Progress() {
				progress = append(progress, p.Message)
			}
			logs := rec.Logs()
			if !reflect.DeepEqual(progress, []string{"half", "done"}) || len(logs) != 1 || logs[0].Logger != "worker" {
				t.Fatalf("got progress %q and logs %v", progress, logs)
			}
		})
	}
}

func TestAProxySendsNoProgressTheClientDidNotAskFor(t *testing.T) {
	t.Parallel()
	for name, target := range proxyTargets(t, chattyServer()) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, fastmcp.NewProxy("proxy", target))
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "work"})
			if err != nil || res.IsError {
				t.Fatalf("got %v, %v", res, err)
			}
		})
	}
}

func TestAProxyRelaysTheBackendsRequestsForInput(t *testing.T) {
	t.Parallel()
	for name, target := range proxyTargets(t, chattyServer()) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true, "reason": "tested"}}, nil
			}
			// The proxy seals the backend's requestState inside its own,
			// with a key the backend does not have, and the backend gets
			// back only the state it sealed.
			proxy := fastmcp.NewProxy("proxy", target, fastmcp.WithStateKey([]byte("a key the backend does not have!!")))
			c := fastmcptest.Connect(t, proxy, client.WithElicitationHandler(approve))
			res, err := c.CallTool(t.Context(), "deploy", map[string]any{"service": "api"})
			if err != nil {
				t.Fatal(err)
			}
			if got := textOf(t, res); got != "deployed api (tested)" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAProxyPassesOnTheMissingCapabilityError(t *testing.T) {
	t.Parallel()
	for name, target := range proxyTargets(t, chattyServer()) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proxy := fastmcp.NewProxy("proxy", target, fastmcp.WithMaskErrorDetails())
			c := fastmcptest.Connect(t, proxy)
			_, err := c.CallTool(t.Context(), "deploy", map[string]any{"service": "api"})
			if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAProxyRefusesARequestStateItDidNotSeal(t *testing.T) {
	t.Parallel()
	forged := mcp.InputResponseMap{}
	cases := map[string]func(context.Context, *mcp.ClientSession) error{
		"a call": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "forecast", Arguments: map[string]any{"city": "Oslo"}, InputResponses: forged, RequestState: "forged"})
			return err
		},
		"a read": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://cities", InputResponses: forged, RequestState: "forged"})
			return err
		},
		"a prompt": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "brief", Arguments: map[string]string{"city": "Oslo"}, InputResponses: forged, RequestState: "forged"})
			return err
		},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(weatherServer().InMemory())))
			err := request(t.Context(), cs)
			if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Message != "Invalid or expired requestState" {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// backgroundRunner runs every tools/call in a detached context, as the
// tasks extension runs a background task.
type backgroundRunner struct{ fastmcp.BaseExtension }

func (backgroundRunner) Identifier() string { return "com.example/background" }

func (backgroundRunner) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	snap, _ := fastmcp.Snapshot(ctx)
	return next(fastmcp.Detach(context.WithoutCancel(ctx), snap, fastmcp.RequestSink{}), req)
}

func TestAProxyDoesNotRunABackendToolAsABackgroundTask(t *testing.T) {
	t.Parallel()
	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(weatherServer().InMemory()), fastmcp.WithExtension(backgroundRunner{}))
	cs := connect(t, proxy)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "forecast", Arguments: map[string]any{"city": "Oslo"}})
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := res.Content[0].(*mcp.TextContent); !res.IsError || !strings.Contains(text.Text, "background task") {
		t.Fatalf("got %v", res.Content[0])
	}
}
