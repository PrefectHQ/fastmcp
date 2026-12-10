package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// The go-sdk contract tests serve a bare go-sdk server, with push.Scope as
// its one middleware, so that they pin go-sdk's behavior and not the
// port's. The method test/push runs a handler each test supplies.

const testMethod = "test/push"

type pushParams struct {
	mcp.ParamsBase
	Pushes int `json:"pushes,omitempty"`
}

type pushResult struct {
	mcp.ResultBase
	Pushed int `json:"pushed"`
}

type pushHandler func(ctx context.Context, ss *mcp.ServerSession, p *pushParams) (*pushResult, error)

// newSDKServer returns a go-sdk server that speaks only 2026-07-28, as the
// port's does, and answers test/push with handle.
func newSDKServer(t *testing.T, handle pushHandler) *mcp.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "contract", Version: "0"}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{"2026-07-28"},
		Capabilities:              &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	if err := mcp.AddReceivingCustomMethod(s, testMethod, handle); err != nil {
		t.Fatal(err)
	}
	s.AddReceivingMiddleware(push.Scope)
	return s
}

// pushN is a handler that pushes p.Pushes notifications from the request,
// numbered from 0.
func pushN(ctx context.Context, _ *mcp.ServerSession, p *pushParams) (*pushResult, error) {
	pusher, ok := push.From(ctx)
	if !ok {
		return nil, errors.New("no pusher in the handler's context")
	}
	for i := range p.Pushes {
		if err := pusher.Notify(ctx, "notifications/test", map[string]int{"n": i}); err != nil {
			return nil, err
		}
	}
	return &pushResult{Pushed: p.Pushes}, nil
}

// failAfterPushes is a handler that runs pushN and then fails with code.
func failAfterPushes(code int64) pushHandler {
	return func(ctx context.Context, ss *mcp.ServerSession, p *pushParams) (*pushResult, error) {
		if _, err := pushN(ctx, ss, p); err != nil {
			return nil, err
		}
		return nil, &jsonrpc.Error{Code: code, Message: "refused"}
	}
}

// sdkHTTP returns go-sdk's stateless handler for s, configured as the
// port's endpoint is, with the given keep-alive interval, behind
// push.Handler.
func sdkHTTP(s *mcp.Server, keepAlive time.Duration) http.Handler {
	return push.Handler(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{
			Stateless: true, PropagateRequestCancellation: true, DisableLocalhostProtection: true,
			StreamKeepAlive: keepAlive,
		},
	), push.DefaultTimeout)
}

// requestMeta is the _meta a 2026-07-28 client sends with every request.
func requestMeta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "contract", "version": "0"},
	}
}

// callBody returns a 2026-07-28 JSON-RPC call of test/push with id and
// params.
func callBody(id int, params map[string]any) []byte {
	params["_meta"] = requestMeta()
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": testMethod, "params": params})
	if err != nil {
		panic(err)
	}
	return data
}

// postCall returns a 2026-07-28 POST of a test/push call with pushes.
func postCall(ctx context.Context, pushes int) *http.Request {
	body := callBody(1, map[string]any{"pushes": pushes})
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	r.Header.Set("Mcp-Method", testMethod)
	return r
}

// decode decodes one JSON-RPC message, failing the test when it does not.
func decode(t *testing.T, data string) jsonrpc.Message {
	t.Helper()
	msg, err := jsonrpc.DecodeMessage([]byte(data))
	if err != nil {
		t.Fatalf("decoding %q: %v", data, err)
	}
	return msg
}

// kinds names each message: its method for a notification, "response"
// for a result, and "error <code>" for an error.
func kinds(t *testing.T, msgs []string) []string {
	t.Helper()
	out := make([]string, len(msgs))
	for i, data := range msgs {
		switch m := decode(t, data).(type) {
		case *jsonrpc.Request:
			out[i] = m.Method
		case *jsonrpc.Response:
			out[i] = "response"
			if wire := (*jsonrpc.Error)(nil); errors.As(m.Error, &wire) {
				out[i] = fmt.Sprintf("error %d", wire.Code)
			}
		}
	}
	return out
}
