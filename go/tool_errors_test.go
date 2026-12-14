package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type failArgs struct {
	Kind string `json:"kind"`
}

// fail returns the kind of error its argument names.
func fail(_ context.Context, in failArgs) (string, error) {
	errs := map[string]error{
		"plain":   errors.New("disk on fire"),
		"shown":   fastmcp.Errorf("query must not be empty"),
		"wrapped": errors.Join(errors.New("context"), fastmcp.Errorf("shown inside")),
	}
	return "", errs[in.Kind]
}

// newFailServer returns a server with the fail tool, built with opts and a
// logger that discards what masking hides.
func newFailServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	opts = append(opts, fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	s := fastmcp.New("errors", opts...)
	fastmcp.AddTool(s, "fail", fail)
	return s
}

// errorText returns the text of an isError result, and fails the test when
// the result is not an error.
func errorText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if !res.IsError || len(res.Content) != 1 {
		t.Fatalf("not an error result: %s", wireJSON(t, res))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("not text: %s", wireJSON(t, res))
	}
	return text.Text
}

func TestHandlerErrorsAreToolErrors(t *testing.T) {
	t.Parallel()
	unmasked := connect(t, newFailServer())
	masked := connect(t, newFailServer(fastmcp.WithMaskErrorDetails()))

	tests := []struct {
		name string
		cs   *mcp.ClientSession
		kind string
		want string
	}{
		{"plain error, unmasked", unmasked, "plain", "Error calling tool 'fail': disk on fire"},
		{"plain error, masked", masked, "plain", "Error calling tool 'fail'"},
		{"fastmcp error, unmasked", unmasked, "shown", "query must not be empty"},
		{"fastmcp error, masked", masked, "shown", "query must not be empty"},
		{"wrapped fastmcp error, masked", masked, "wrapped", "shown inside"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := callTool(t, tt.cs, "fail", map[string]any{"kind": tt.kind})
			if got := errorText(t, res); got != tt.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestJSONRPCErrorReturnedDirectlyIsAProtocolError(t *testing.T) {
	t.Parallel()
	s := newFailServer(fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "rpc", func(context.Context, struct{}) (string, error) {
		return "", &jsonrpc.Error{Code: 4242, Message: "the author's message"}
	})
	cs := connect(t, s)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "rpc"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != 4242 || rpcErr.Message != "the author's message" {
		t.Fatalf("got %v", err)
	}
}

// errUpstream is what the go-sdk client returns when another MCP server
// answers with an error.
var errUpstream = &jsonrpc.Error{Code: -32603, Message: `pq: password authentication failed for user "admin"`}

func TestWrappedJSONRPCErrorIsAToolError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []fastmcp.ServerOption
		err  error
		want string
	}{
		{
			"masked",
			[]fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			fmt.Errorf("listing users: %w", errUpstream), "Error calling tool 'rpc'",
		},
		{
			"marked visible, masked",
			[]fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			fastmcp.Errorf("listing users: %w", &jsonrpc.Error{Code: -32603, Message: "busy"}), "listing users: busy",
		},
		{
			"unmasked", nil,
			fmt.Errorf("listing users: %w", errUpstream), `Error calling tool 'rpc': listing users: pq: password authentication failed for user "admin"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newFailServer(tt.opts...)
			fastmcp.AddTool(s, "rpc", func(context.Context, struct{}) (string, error) { return "", tt.err })
			cs := connect(t, s)

			res := callTool(t, cs, "rpc", nil)

			if got := errorText(t, res); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWrappedMissingCapabilityErrorIsAProtocolError(t *testing.T) {
	t.Parallel()
	s := newFailServer(fastmcp.WithMaskErrorDetails())
	missing := &jsonrpc.Error{Code: mcp.CodeMissingRequiredClientCapabilities, Message: "sampling required"}
	fastmcp.AddTool(s, "rpc", func(context.Context, struct{}) (string, error) {
		return "", fmt.Errorf("upstream: %w", missing)
	})
	cs := connect(t, s)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "rpc"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities {
		t.Fatalf("got %v", err)
	}
}

func TestOutputThatDoesNotMarshalIsAToolError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("errors")
	fastmcp.AddTool(s, "nan", func(context.Context, struct{}) (float64, error) { return math.NaN(), nil })
	cs := connect(t, s)

	res := callTool(t, cs, "nan", nil)

	if got := errorText(t, res); got != "Error calling tool 'nan': json: unsupported value: NaN" {
		t.Fatalf("got %q", got)
	}
}

type whenArgs struct {
	When time.Time `json:"when"`
}

type levelArgs struct {
	Level int8 `json:"level"`
}

func TestInvalidArgumentsAreToolErrors(t *testing.T) {
	t.Parallel()
	// Masking is on to show that argument errors are never hidden: they
	// describe the caller's mistake, not the server.
	s := newFailServer(fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "add", add)
	fastmcp.AddTool(s, "when", func(_ context.Context, in whenArgs) (time.Time, error) { return in.When, nil })
	fastmcp.AddTool(s, "level", func(_ context.Context, in levelArgs) (int8, error) { return in.Level, nil })
	cs := connect(t, s)

	tests := []struct {
		name string
		tool string
		args any
		want string
	}{
		{
			"wrong type", "add",
			map[string]any{"a": "x"},
			`invalid arguments: "a" must be an integer, not a string`,
		},
		{
			"missing required", "add",
			map[string]any{},
			`invalid arguments: "a" is required`,
		},
		{
			"unknown property", "add",
			map[string]any{"a": 1, "c": 3},
			`invalid arguments: "c" is not in the schema`,
		},
		{
			"does not decode", "when",
			map[string]any{"when": "noon"},
			`invalid arguments: parsing time "noon" as "2006-01-02T15:04:05Z07:00": cannot parse "noon" as "2006"`,
		},
		{
			"out of range for the Go type", "level",
			map[string]any{"level": 300},
			`invalid arguments: "level" must be at most 127`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := callTool(t, cs, tt.tool, tt.args)
			if got := errorText(t, res); got != tt.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestDefaultsFillMissingArguments(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "add", add)
	cs := connect(t, s)

	res := callTool(t, cs, "add", map[string]any{"a": 1})

	if got := wireJSON(t, res.StructuredContent); got != `{"sum":3}` {
		t.Fatalf("got %s", got)
	}
}
