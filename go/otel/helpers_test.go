package otel_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// recorder collects the spans of one test.
type recorder struct {
	exporter *tracetest.InMemoryExporter
	provider *sdktrace.TracerProvider
}

func newRecorder(opts ...sdktrace.TracerProviderOption) recorder {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(append([]sdktrace.TracerProviderOption{sdktrace.WithSyncer(exporter)}, opts...)...)
	return recorder{exporter: exporter, provider: provider}
}

// option records with the recorder's provider, under mode.
func (r recorder) options(mode otel.Mode) []otel.Option {
	return []otel.Option{otel.WithTracerProvider(r.provider), otel.WithMode(mode)}
}

func (r recorder) spans() tracetest.SpanStubs { return r.exporter.GetSpans() }

// named returns the one span named name, and fails the test when there
// is not exactly one.
func (r recorder) named(t *testing.T, name string) tracetest.SpanStub {
	t.Helper()
	var found []tracetest.SpanStub
	for _, s := range r.spans() {
		if s.Name == name {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d spans named %q in %v", len(found), name, names(r.spans()))
	}
	return found[0]
}

func names(spans tracetest.SpanStubs) []string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Name)
	}
	return out
}

// attrs returns the span's attributes as a map of their values.
func attrs(kvs []attribute.KeyValue) map[string]any {
	m := map[string]any{}
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value.AsInterface()
	}
	return m
}

// withoutRequestID returns the attributes without jsonrpc.request.id,
// whose value depends on how many requests the client sent before.
func withoutRequestID(m map[string]any) map[string]any {
	delete(m, "jsonrpc.request.id")
	return m
}

type userArgs struct {
	UserID string `json:"user_id"`
}

type nameArgs struct {
	Name string `json:"name"`
}

// newServer returns a server named test-server, recorded by r, with a
// tool, a resource, a template, and a prompt as in Python FastMCP's
// tracing tests, and a tool that fails.
func newServer(r recorder, opts ...fastmcp.ServerOption) *fastmcp.Server {
	return newServerAs("test-server", r, otel.ModeNative, opts...)
}

func newServerAs(name string, r recorder, mode otel.Mode, opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New(name, append([]fastmcp.ServerOption{fastmcp.WithTelemetry(otel.NewTelemetry(r.options(mode)...))}, opts...)...)
	stock(s)
	return s
}

// stock adds the components of Python FastMCP's tracing tests to s.
func stock(s *fastmcp.Server) {
	fastmcp.AddTool(s, "greet", func(_ context.Context, in nameArgs) (string, error) {
		return "Hello, " + in.Name + "!", nil
	})
	fastmcp.AddTool(s, "failing_tool", func(context.Context, struct{}) (string, error) {
		return "", errors.New("Something went wrong")
	})
	fastmcp.AddResource(s, "config://app", func(context.Context) (string, error) { return "app_config_data", nil })
	fastmcp.AddResourceTemplate(s, "users://{user_id}/profile", func(_ context.Context, in userArgs) (string, error) {
		return "profile for " + in.UserID, nil
	})
	fastmcp.AddPrompt(s, "greeting", func(_ context.Context, in nameArgs) (string, error) {
		return "Hello, " + in.Name + "!", nil
	})
}

func eventNames(s tracetest.SpanStub) []string {
	var out []string
	for _, e := range s.Events {
		out = append(out, e.Name)
	}
	return slices.Clip(out)
}
