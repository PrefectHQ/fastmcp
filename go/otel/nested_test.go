package otel_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// readerServer returns a server with a tool that reads uri in process,
// through read, and returns the error the read returned.
func readerServer(r recorder, read func(ctx context.Context) error, opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := newServer(r, opts...)
	fastmcp.AddResource(s, "data://secret", func(context.Context) (string, error) {
		return "", errors.New("the password is hunter2")
	})
	fastmcp.AddResource(s, "data://shown", func(context.Context) (string, error) {
		return "", fastmcp.Errorf("no data today")
	})
	fastmcp.AddResource(s, "data://gone", func(context.Context) (string, error) {
		return "", fmt.Errorf("deleted: %w", fastmcp.ErrNotFound)
	})
	fastmcp.AddTool(s, "reader", func(ctx context.Context, _ struct{}) (string, error) {
		_ = read(ctx)
		return "read", nil
	})
	return s
}

func readURI(uri string) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := fastmcp.ReadResource(ctx, uri)
		return err
	}
}

func TestACallInsideARequestGetsAnInternalSpanUnderIt(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, readerServer(r, readURI("config://app")))
	if _, err := c.CallTool(t.Context(), "reader", nil); err != nil {
		t.Fatal(err)
	}

	outer, inner := r.named(t, "tools/call reader"), r.named(t, "resources/read")

	if inner.SpanKind != trace.SpanKindInternal || inner.Parent.SpanID() != outer.SpanContext.SpanID() {
		t.Errorf("inner span is %v under %v, want internal under %v", inner.SpanKind, inner.Parent, outer.SpanContext)
	}
	if got := attrs(inner.Attributes)["fastmcp.component.key"]; got != "resource:config://app@" {
		t.Errorf("component key = %v, want resource:config://app@", got)
	}
}

// The error an in-process call records: the client's code and the text
// the client would receive, masked when the server masks errors, as
// Python's span records the masked error the server raises.
func TestInternalSpansRecordErrorsAsTheServerShowsThem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		uri         string
		opts        []fastmcp.ServerOption
		errorType   string
		description string
	}{
		{"unmasked", "data://secret", nil, "-32603", "the password is hunter2"},
		{"masked", "data://secret", []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, "-32603", "Error reading resource 'data://secret'"},
		{"masked, shown", "data://shown", []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, "-32603", "no data today"},
		{"not found", "data://gone", nil, "-32602", "Resource not found: 'data://gone'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			c := fastmcptest.Connect(t, readerServer(r, readURI(tt.uri), tt.opts...))
			if _, err := c.CallTool(t.Context(), "reader", nil); err != nil {
				t.Fatal(err)
			}

			span := r.named(t, "resources/read")

			got := attrs(span.Attributes)
			if got["error.type"] != tt.errorType || got["rpc.response.status_code"] != tt.errorType {
				t.Errorf("error.type = %v, status code = %v, want %s", got["error.type"], got["rpc.response.status_code"], tt.errorType)
			}
			if span.Status.Code != codes.Error || span.Status.Description != tt.description {
				t.Errorf("status = %+v, want error %q", span.Status, tt.description)
			}
		})
	}
}

func TestSuppressRecordsNoSpanForTheCallsItCovers(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, readerServer(r, func(ctx context.Context) error {
		return readURI("config://app")(otel.Suppress(ctx))
	}))
	if _, err := c.CallTool(t.Context(), "reader", nil); err != nil {
		t.Fatal(err)
	}

	if got := names(r.spans()); len(got) != 2 {
		t.Errorf("spans = %q, want server/discover and tools/call reader", got)
	}
}

func TestUnsampledRequestsRecordNothing(t *testing.T) {
	t.Parallel()
	r := newRecorder(sdktrace.WithSampler(sdktrace.NeverSample()))
	c := fastmcptest.Connect(t, readerServer(r, readURI("data://secret")))
	if _, err := c.CallTool(t.Context(), "reader", nil); err != nil {
		t.Fatal(err)
	}

	if got := names(r.spans()); len(got) != 0 {
		t.Errorf("spans = %q, want none", got)
	}
}

// spanningMiddleware records a span of its own around the rest of the
// chain.
type spanningMiddleware struct {
	fastmcp.BaseMiddleware
	tracer trace.Tracer
}

func (m spanningMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	ctx, span := m.tracer.Start(ctx, "middleware")
	defer span.End()
	return next(ctx, method, req)
}

func TestAMiddlewaresOwnSpanGetsAServerSpanForTheRouteUnderIt(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	s := newServer(r, fastmcp.WithMiddleware(spanningMiddleware{tracer: r.provider.Tracer("app")}))
	c := fastmcptest.Connect(t, s)
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
		t.Fatal(err)
	}

	routed := r.named(t, "tools/call greet")
	var mwID trace.SpanID
	for _, s := range r.spans() {
		if s.Name == "middleware" && s.Parent.IsValid() {
			if p := r.named(t, "tools/call"); s.Parent.SpanID() == p.SpanContext.SpanID() {
				mwID = s.SpanContext.SpanID()
			}
		}
	}

	if routed.SpanKind != trace.SpanKindServer || !mwID.IsValid() || routed.Parent.SpanID() != mwID {
		t.Errorf("routed span is %v under %v, want a server span under the middleware's span", routed.SpanKind, routed.Parent)
	}
}
