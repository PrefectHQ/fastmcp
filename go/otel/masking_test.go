package otel_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// leakyChild returns a server named child, built with opts, whose tool
// leak fails with a secret in its message.
func leakyChild(opts ...fastmcp.ServerOption) *fastmcp.Server {
	child := fastmcp.New("child", opts...)
	fastmcp.AddTool(child, "leak", func(context.Context, struct{}) (string, error) {
		return "", errors.New("db password=hunter2")
	})
	return child
}

// failures returns each span's status description and its exception
// events' messages, by span name.
func failures(spans tracetest.SpanStubs) map[string][]string {
	out := map[string][]string{}
	for _, s := range spans {
		got := []string{s.Status.Code.String(), s.Status.Description}
		for _, e := range s.Events {
			message, _ := attrs(e.Attributes)["exception.message"].(string)
			got = append(got, message)
		}
		out[s.Name] = got
	}
	return out
}

// Each span records the error as the server whose route the span belongs
// to shows it, as Python's spans record the error each server raises: a
// mounted server that masks records the masked message, and a parent
// that does not mask sends that message on.
func TestAMountedServerRecordsItsErrorsAsItMasksThem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		parent      []fastmcp.ServerOption
		child       []fastmcp.ServerOption
		childSpans  []string
		parentSpans []string
	}{
		{
			name:        "the child masks",
			child:       []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			childSpans:  []string{"Error", "Error calling tool 'leak'", "Error calling tool 'leak'"},
			parentSpans: []string{"Error", "Error calling tool 'leak'", "Error calling tool 'leak'"},
		},
		{
			name:        "the parent masks",
			parent:      []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			childSpans:  []string{"Error", "Error calling tool 'leak': db password=hunter2", "Error calling tool 'leak': db password=hunter2"},
			parentSpans: []string{"Error", "Error calling tool 'c_leak'", "Error calling tool 'c_leak'"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			parent := fastmcp.New("parent", append(tt.parent, fastmcp.WithTelemetry(otel.NewTelemetry(r.options(otel.ModeNative)...)))...)
			parent.Mount(leakyChild(tt.child...), fastmcp.WithNamespace("c"))
			c := fastmcptest.Connect(t, parent)
			if _, err := c.CallTool(t.Context(), "c_leak", nil); err == nil {
				t.Fatal("the call succeeded")
			}

			got := failures(r.spans())

			want := map[string][]string{
				"tools/call c_leak": tt.parentSpans,
				"delegate leak":     tt.childSpans,
				"tools/call leak":   tt.childSpans,
				"server/discover":   {"Unset", ""},
			}
			if !maps.EqualFunc(got, want, func(a, b []string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }) {
				t.Errorf("failures = %v, want %v", got, want)
			}
		})
	}
}

// panicky is a provider whose tool boom panics, past the recovery that
// turns a handler's panic into an error.
type panicky struct{ fastmcp.BaseProvider }

func (panicky) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "boom", InputSchema: map[string]any{"type": "object"}}}, nil
}

func (panicky) CallTool(context.Context, *mcp.CallToolRequest) (mcp.Result, bool, error) {
	panic("provider exploded with password=hunter2")
}

// A panic in a mounted server's routing fails every span it passes
// through, each recording only what the server whose span it is shows.
func TestAPanicInAMountedServerFailsEachSpanAsMasked(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	parent := fastmcp.New("parent", fastmcp.WithMaskErrorDetails(), fastmcp.WithTelemetry(otel.NewTelemetry(r.options(otel.ModeNative)...)))
	child := fastmcp.New("child", fastmcp.WithMaskErrorDetails())
	child.AddProvider(panicky{})
	parent.Mount(child, fastmcp.WithNamespace("c"))
	c := fastmcptest.Connect(t, parent)
	if _, err := c.CallTool(t.Context(), "c_boom", nil); err == nil {
		t.Fatal("the call succeeded")
	}

	for _, name := range []string{"tools/call c_boom", "delegate boom", "tools/call boom"} {
		span := r.named(t, name)
		if span.Status.Code != codes.Error {
			t.Errorf("%s has status %v, want Error", name, span.Status.Code)
		}
	}
	for name, recorded := range failures(r.spans()) {
		if strings.Contains(strings.Join(recorded, "|"), "hunter2") {
			t.Errorf("%s records %q", name, recorded)
		}
	}
}
