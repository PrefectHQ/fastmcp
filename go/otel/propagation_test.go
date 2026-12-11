package otel_test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// ambient is the span context of an HTTP server span that a program's
// own instrumentation would start around the MCP handler.
var ambient = trace.NewSpanContext(trace.SpanContextConfig{
	TraceID:    trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
	SpanID:     trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8},
	TraceFlags: trace.FlagsSampled,
})

// withAmbient serves h with ambient as the current span of each request.
func withAmbient(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(trace.ContextWithSpanContext(r.Context(), ambient)))
	})
}

// connectHTTP serves h over HTTP and connects a client with opts.
func connectHTTP(t *testing.T, h http.Handler, opts ...client.Option) *client.Client {
	t.Helper()
	web := httptest.NewServer(h)
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(web.Client())), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestTheClientsSpanIsTheParentOfTheServersSpan(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, newServer(r), client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
		t.Fatal(err)
	}

	var clientSpan, serverSpan trace.SpanContext
	var parent trace.SpanContext
	for _, s := range r.spans() {
		if s.Name == "tools/call greet" && s.SpanKind == trace.SpanKindClient {
			clientSpan = s.SpanContext
		}
		if s.Name == "tools/call greet" && s.SpanKind == trace.SpanKindServer {
			serverSpan, parent = s.SpanContext, s.Parent
		}
	}

	if !clientSpan.IsValid() || parent.SpanID() != clientSpan.SpanID() || serverSpan.TraceID() != clientSpan.TraceID() {
		t.Errorf("server span %v has parent %v, want the client span %v", serverSpan, parent, clientSpan)
	}
}

func TestAnHTTPSpanIsTheParentWithoutTraceContextInMeta(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := connectHTTP(t, withAmbient(newServer(r).Handler()))
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
		t.Fatal(err)
	}

	span := r.named(t, "tools/call greet")

	if span.Parent.SpanID() != ambient.SpanID() || len(span.Links) != 0 {
		t.Errorf("parent = %v, links = %v; want the HTTP span as parent and no link", span.Parent, span.Links)
	}
}

func TestTraceContextInMetaDisplacesAnHTTPSpanToALink(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := connectHTTP(t, withAmbient(newServer(r).Handler()), client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
		t.Fatal(err)
	}

	var span, clientSpan trace.SpanContext
	server := r.spans()[0]
	for _, s := range r.spans() {
		if s.SpanKind == trace.SpanKindClient && s.Name == "tools/call greet" {
			clientSpan = s.SpanContext
		}
		if s.SpanKind == trace.SpanKindServer && s.Name == "tools/call greet" {
			server, span = s, s.SpanContext
		}
	}

	if !span.IsValid() || server.Parent.SpanID() != clientSpan.SpanID() {
		t.Errorf("parent = %v, want the client span %v", server.Parent, clientSpan)
	}
	if len(server.Links) != 1 || server.Links[0].SpanContext.SpanID() != ambient.SpanID() {
		t.Fatalf("links = %v, want one to the HTTP span", server.Links)
	}
	want := map[string]any{"fastmcp.link.kind": "http_ambient"}
	if got := attrs(server.Links[0].Attributes); !maps.Equal(got, want) {
		t.Errorf("link attributes = %v, want %v", got, want)
	}
}

func TestALinkToASpanOutsideHTTPHasNoKind(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	s := newServer(r)
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Run(trace.ContextWithSpanContext(t.Context(), ambient), fastmcp.WithIO(serverIn, serverOut))
	}()
	t.Cleanup(func() { <-done })
	c, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: clientIn, Writer: clientOut},
		client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
		t.Fatal(err)
	}

	var links []sdktrace.Link
	for _, span := range r.spans() {
		if span.SpanKind == trace.SpanKindServer && span.Name == "tools/call greet" {
			links = span.Links
		}
	}

	if len(links) != 1 || links[0].SpanContext.SpanID() != ambient.SpanID() || len(links[0].Attributes) != 0 {
		t.Errorf("links = %v, want one to the outer span, with no attributes", links)
	}
}

// tracedHandlerServer returns a server, recorded under mode, whose tool
// records a span of its own named "handler" with tracer.
func tracedHandlerServer(r recorder, mode otel.Mode) *fastmcp.Server {
	s := newServerAs("test-server", r, mode)
	tracer := r.provider.Tracer("app")
	fastmcp.AddTool(s, "work", func(ctx context.Context, _ struct{}) (string, error) {
		_, span := tracer.Start(ctx, "handler")
		span.End()
		return "done", nil
	})
	return s
}

// The parent of a handler's own span under each mode: the client's span
// when the server propagates, and none when it is off. Native mode puts
// the server's span between them.
func TestModesDecideTheParentOfAHandlersSpan(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode        otel.Mode
		serverSpans int
		parentKind  trace.SpanKind
	}{
		{otel.ModeNative, 2, trace.SpanKindServer},
		{otel.ModePropagationOnly, 0, trace.SpanKindClient},
		{otel.ModeOff, 0, trace.SpanKindUnspecified},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			c := fastmcptest.Connect(t, tracedHandlerServer(r, tt.mode), client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
			if _, err := c.CallTool(t.Context(), "work", nil); err != nil {
				t.Fatal(err)
			}

			kinds := map[trace.SpanID]trace.SpanKind{}
			serverSpans := 0
			for _, s := range r.spans() {
				kinds[s.SpanContext.SpanID()] = s.SpanKind
				if s.SpanKind == trace.SpanKindServer {
					serverSpans++
				}
			}
			handler := r.named(t, "handler")

			if serverSpans != tt.serverSpans {
				t.Errorf("%d server spans, want %d", serverSpans, tt.serverSpans)
			}
			if got := kinds[handler.Parent.SpanID()]; got != tt.parentKind || handler.Parent.IsValid() != (tt.parentKind != trace.SpanKindUnspecified) {
				t.Errorf("handler's parent is a %v span (%v), want %v", got, handler.Parent, tt.parentKind)
			}
		})
	}
}
