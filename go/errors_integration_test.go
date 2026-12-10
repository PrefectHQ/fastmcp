package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type countArgs struct {
	Count int `json:"count"`
}

// failingServer masks error details and has a handler for each way a
// request can fail.
func failingServer() *fastmcp.Server {
	s := fastmcp.New("failing", withTestStateKey(), quiet(), fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "hidden", func(context.Context, struct{}) (string, error) {
		return "", errors.New("database password is hunter2")
	})
	fastmcp.AddTool(s, "shown", func(context.Context, struct{}) (string, error) {
		return "", fastmcp.Errorf("query must not be empty")
	})
	fastmcp.AddResource(s, "fail://hidden", func(context.Context) (string, error) {
		return "", errors.New("database password is hunter2")
	})
	fastmcp.AddResource(s, "fail://shown", func(context.Context) (string, error) {
		return "", fastmcp.Errorf("the note is locked")
	})
	fastmcp.AddResource(s, "fail://gone", func(context.Context) (string, error) {
		return "", fmt.Errorf("note 7: %w", fastmcp.ErrNotFound)
	})
	fastmcp.AddPrompt(s, "count", func(context.Context, countArgs) (string, error) { return "", nil })
	return s
}

func TestToolErrorsReadTheSameOnEveryTransport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		tool string
		want string
	}{
		{"hidden", "internal error; the server logged the details"},
		{"shown", "query must not be empty"},
	}
	for _, tt := range tests {
		for _, tr := range fastmcptest.Transports() {
			t.Run(tt.tool+"/"+tr.Name, func(t *testing.T) {
				t.Parallel()
				c := tr.Connect(t, failingServer())

				_, err := c.CallTool(t.Context(), tt.tool, nil)

				toolErr, ok := errors.AsType[*client.ToolError](err)
				if !ok || toolErr.Message != tt.want {
					t.Fatalf("got %v, want a tool error %q", err, tt.want)
				}
			})
		}
	}
}

// requestCalls fail with a JSON-RPC error, not a tool error.
var requestCalls = []struct {
	name     string
	call     func(ctx context.Context, c *client.Client) error
	wantCode int64
	wantMsg  string
}{
	{"hidden resource error", func(ctx context.Context, c *client.Client) error {
		_, err := c.ReadResource(ctx, "fail://hidden")
		return err
	}, jsonrpc.CodeInternalError, "internal error; the server logged the details"},
	{"shown resource error", func(ctx context.Context, c *client.Client) error {
		_, err := c.ReadResource(ctx, "fail://shown")
		return err
	}, jsonrpc.CodeInternalError, "the note is locked"},
	{"resource handler not found", func(ctx context.Context, c *client.Client) error {
		_, err := c.ReadResource(ctx, "fail://gone")
		return err
	}, jsonrpc.CodeInvalidParams, "Resource not found"},
	{"unknown resource", func(ctx context.Context, c *client.Client) error {
		_, err := c.ReadResource(ctx, "fail://unknown")
		return err
	}, jsonrpc.CodeInvalidParams, "Resource not found"},
	{"bad prompt argument", func(ctx context.Context, c *client.Client) error {
		_, err := c.GetPrompt(ctx, "count", map[string]string{"count": "many"})
		return err
	}, jsonrpc.CodeInvalidParams, `argument "count": invalid character 'm' looking for beginning of value`},
}

func TestRequestErrorsCarryTheSameCodeOnEveryTransport(t *testing.T) {
	t.Parallel()
	for _, tt := range requestCalls {
		for _, tr := range fastmcptest.Transports() {
			t.Run(tt.name+"/"+tr.Name, func(t *testing.T) {
				t.Parallel()
				c := tr.Connect(t, failingServer())

				err := tt.call(t.Context(), c)

				rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
				if !ok || rpcErr.Code != tt.wantCode || rpcErr.Message != tt.wantMsg {
					t.Fatalf("got %v (%#v), want code %d and message %q", err, rpcErr, tt.wantCode, tt.wantMsg)
				}
			})
		}
	}
}
