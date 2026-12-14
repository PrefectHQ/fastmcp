package fastmcp_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type slotParams struct {
	Slot string `json:"slot"`
}

// writeNilMap panics the way a common handler bug does: it writes to a map
// that a caller forgot to make.
func writeNilMap() string { return writeTo(nil) }

func writeTo(m map[string]string) string {
	m["key"] = "value"
	return m["key"]
}

// panickingServer has a tool, a resource, a template, and a prompt whose
// handlers all panic, and one tool that works.
func panickingServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("panics", opts...)
	fastmcp.AddTool(s, "boom", func(context.Context, struct{}) (string, error) { return writeNilMap(), nil })
	fastmcp.AddTool(s, "fine", func(context.Context, struct{}) (string, error) { return "still serving", nil })
	fastmcp.AddResource(s, "boom://fixed", func(context.Context) (string, error) { return writeNilMap(), nil })
	fastmcp.AddResourceTemplate(s, "boom://slot/{slot}", func(context.Context, slotParams) (string, error) {
		return writeNilMap(), nil
	})
	fastmcp.AddPrompt(s, "boom", func(context.Context, struct{}) (string, error) { return writeNilMap(), nil })
	return s
}

func TestPanickingToolIsAToolError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []fastmcp.ServerOption
		want string
	}{
		{"masked", []fastmcp.ServerOption{quiet(), fastmcp.WithMaskErrorDetails()}, "Error calling tool 'boom'"},
		{"unmasked", []fastmcp.ServerOption{quiet()}, "Error calling tool 'boom': fastmcp: the handler panicked: assignment to entry in nil map"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, panickingServer(tt.opts...))

			res := callTool(t, cs, "boom", nil)

			if got := errorText(t, res); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPanickingReadsAndPromptsAreInternalErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		call func(context.Context, *mcp.ClientSession) error
		want string
	}{
		{"resource", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "boom://fixed"})
			return err
		}, "Error reading resource 'boom://fixed'"},
		{"template", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "boom://slot/a"})
			return err
		}, "Error reading resource 'boom://slot/a'"},
		{"prompt", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "boom"})
			return err
		}, "Error rendering prompt 'boom'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, panickingServer(quiet(), fastmcp.WithMaskErrorDetails()))

			err := tt.call(t.Context(), cs)

			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Code != jsonrpc.CodeInternalError || rpcErr.Message != tt.want {
				t.Fatalf("got %v, want internal error %q", err, tt.want)
			}
		})
	}
}

func TestServerKeepsServingAfterAPanic(t *testing.T) {
	t.Parallel()
	cs := connect(t, panickingServer(quiet()))
	callTool(t, cs, "boom", nil)

	res := callTool(t, cs, "fine", nil)

	if got := resultJSON(t, res); !strings.Contains(got, "still serving") {
		t.Fatalf("got %s", got)
	}
}

func TestPanicIsLoggedWithItsStack(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	cs := connect(t, panickingServer(logs.logger(), fastmcp.WithMaskErrorDetails()))

	callTool(t, cs, "boom", nil)

	r := <-logs.records
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	if r.Level != slog.LevelError || attrs["panic"] != "assignment to entry in nil map" ||
		!strings.Contains(attrs["stack"], "writeNilMap") {
		t.Fatalf("got %s %v", r.Message, attrs)
	}
}
