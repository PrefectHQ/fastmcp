package otel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// Telemetry records a server's requests as spans; set it on a server with
// [fastmcp.WithTelemetry]. It is Python FastMCP's server tracing:
//
//   - Each request gets one SERVER span, named after its method, opened
//     before the server's middleware, so a request that middleware refuses
//     is recorded too. When the request reaches a component, the span is
//     renamed after it, such as "tools/call greet" or "prompts/get
//     welcome", and gets the component's attributes.
//   - A call the request makes inside the server, such as
//     [fastmcp.ReadResource] from a tool, gets an INTERNAL span under it.
//   - A call to a server mounted on this one gets an INTERNAL span named
//     "delegate" and the mounted server's name for the component, with the
//     mounted server's own INTERNAL span under it.
//   - The parent of the SERVER span is the span named by the traceparent in
//     the request's _meta. When the request arrived inside another span,
//     such as an HTTP server span, that span is the parent when _meta names
//     none and is linked otherwise.
//
// A failed request's span has status Error, error.type, and an exception
// event. Each span records an error as the server it belongs to shows it
// to a client, with [fastmcp.Server.ErrorResponse]: the request's span as
// the client receives it, and a mounted server's spans as that server
// sends it on, so a server built with [fastmcp.WithMaskErrorDetails]
// records no detail that it hides. A panic is recorded the same way, as
// the internal error the client receives.
type Telemetry struct {
	tracer trace.Tracer
	mode   Mode
}

var _ fastmcp.Telemetry = (*Telemetry)(nil)

// NewTelemetry returns a Telemetry configured by opts. Without
// [WithMode], it reads the mode from [ModeEnv], and panics when that
// holds anything but a mode.
func NewTelemetry(opts ...Option) *Telemetry {
	c := newConfig(opts)
	return &Telemetry{tracer: c.tracer(), mode: c.tracingMode()}
}

type (
	// requestSpanKey holds the request's *requestSpan, which the route
	// renames.
	requestSpanKey struct{}
	// routeServerKey holds the server whose routing has claimed a span in
	// the context's request: a later route there is a call inside it.
	routeServerKey struct{}
	// propagatedKey marks a context to which the trace context of the
	// request's _meta has been applied.
	propagatedKey struct{}
	// routeSpanKey holds the span of the innermost route that recorded
	// one, which a mounted server's route marks as delegating to it.
	routeSpanKey struct{}
	// lookupKey marks the lookups that resolve a component for a span, so
	// that the routes of mounted servers that a lookup lists through
	// record nothing.
	lookupKey struct{}
)

// Request records the request in a SERVER span, unless it is a
// notification.
func (t *Telemetry) Request(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if t.mode == ModeOff || strings.HasPrefix(method, "notifications/") {
		return next(ctx, method, req)
	}
	if t.mode.effective(ctx) == ModePropagationOnly {
		return next(propagated(ctx, req), method, req)
	}
	attrs := make([]attribute.KeyValue, 0, 16)
	attrs = append(attrs, keySeam.Bool(true), keyMethod.String(method), keyServerName.String(s.Name()))
	attrs = requestAttributes(ctx, req, attrs)
	parent, links := parentOf(ctx, req)
	ctx, span := t.tracer.Start(parent, method, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...), trace.WithLinks(links...))
	rs := &requestSpan{span: span}
	ctx = context.WithValue(context.WithValue(ctx, requestSpanKey{}, rs), propagatedKey{}, true)
	return run(ctx, s, span, method, req, func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		rs.finish(ctx, s, method, req, err)
		return res, err
	})
}

// requestSpan is a request's SERVER span, which the route names after the
// component the request reaches.
//
// Route may run on a goroutine of its own and finish after the request
// does: ToolTimeoutMiddleware runs the rest of the chain on one, and
// answers at its limit whether or not the call has reached the route. The
// span's name would then depend on which goroutine ran first, so naming
// and finishing take turns under mu, and a call that timed out before its
// route named the span is named by finish instead, after the tool it
// called. The route only calls the span's methods, which are safe for
// concurrent use, and records nothing else for the request.
type requestSpan struct {
	span trace.Span
	mu   sync.Mutex
	// named is true once the span has its component's name, and finished
	// once the request has returned, after which the span is not renamed.
	named, finished bool
}

// name renames the span to name and sets each list of attrs on it in
// turn, unless it is named already or the request has finished.
func (r *requestSpan) name(name string, attrs ...[]attribute.KeyValue) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.named || r.finished {
		return
	}
	r.named = true
	r.span.SetName(name)
	for _, a := range attrs {
		r.span.SetAttributes(a...)
	}
}

// finish marks the request finished. A tool call that timed out before its
// route named the span was on its way to the tool when the timeout
// answered, so finish names the span after the tool first, with the
// attributes the route opens with. The component's own attributes come
// from a lookup that only the route can make, so the span has none.
func (r *requestSpan) finish(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, err error) {
	if errors.Is(err, fastmcp.ErrToolTimeout) {
		r.name(routeSpan(ctx, s, method, componentTypes[method], req))
	}
	r.mu.Lock()
	r.finished = true
	r.mu.Unlock()
}

// Route renames the request's SERVER span after the component the request
// reaches and adds the component's attributes, or records a call inside
// the request in an INTERNAL span.
func (t *Telemetry) Route(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	componentType, traced := componentTypes[method]
	if !traced || t.mode == ModeOff || ctx.Value(lookupKey{}) != nil {
		return next(ctx, method, req)
	}
	if t.mode.effective(ctx) == ModePropagationOnly {
		return next(propagated(ctx, req), method, req)
	}
	if outer, ok := ctx.Value(routeServerKey{}).(*fastmcp.Server); ok {
		return t.inside(ctx, s, outer, method, componentType, req, next)
	}
	ctx = context.WithValue(ctx, routeServerKey{}, s)
	rs, ok := ctx.Value(requestSpanKey{}).(*requestSpan)
	// Span values need not be comparable, so the current span is told by
	// its span context. Request records the route's error on it.
	if ok && trace.SpanContextFromContext(ctx).Equal(rs.span.SpanContext()) {
		if !rs.span.IsRecording() {
			return next(ctx, method, req)
		}
		name, attrs := routeSpan(ctx, s, method, componentType, req)
		rs.name(name, attrs, resolve(ctx, req).attrs)
		return next(context.WithValue(ctx, routeSpanKey{}, rs.span), method, req)
	}
	// Without the request's span as the current span, which a middleware
	// layer that starts a span of its own or a server reached without
	// this Telemetry's Request leaves, the route opens a SERVER span, as
	// Python's server_span does outside its seam.
	var links []trace.Link
	parent := ctx
	if !ok {
		parent, links = parentOf(ctx, req)
	}
	name, attrs := routeSpan(ctx, s, method, componentType, req)
	ctx, span := t.tracer.Start(parent, name, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...), trace.WithLinks(links...))
	return traceRoute(ctx, s, span, method, req, next)
}

// inside records a route inside one that has claimed a span: a call to a
// mounted server, when s is not outer, or else a call within s.
func (t *Telemetry) inside(ctx context.Context, s, outer *fastmcp.Server, method, componentType string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if !trace.SpanFromContext(ctx).IsRecording() {
		return next(ctx, method, req)
	}
	ctx = context.WithValue(ctx, routeServerKey{}, s)
	name, attrs := routeSpan(ctx, s, method, componentType, req)
	if target, call := callTarget(req); call && s != outer {
		r := resolve(ctx, req)
		if !r.found {
			// The parent offers the request to each mounted server in
			// turn, and only the one that serves the component gets
			// spans.
			return next(ctx, method, req)
		}
		// The parent's span names the component the parent offers, which
		// the mounted server provides, as Python's FastMCPProvider
		// components report.
		if parent, ok := ctx.Value(routeSpanKey{}).(trace.Span); ok {
			parent.SetAttributes(keyProviderType.String(providerMounted), r.original)
		}
		delegated, delegate := t.tracer.Start(ctx, "delegate "+target, trace.WithAttributes(
			keyProviderType.String(providerMounted), keyComponentKey.String(target), keyMethod.String(method)))
		return run(delegated, s, delegate, method, req, func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			ctx, span := t.tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attrs...))
			return traceRoute(ctx, s, span, method, req, next)
		})
	}
	ctx, span := t.tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attrs...))
	return traceRoute(ctx, s, span, method, req, next)
}

// run runs next and ends span, which it records next's failure on: the
// error it returns, or the panic it raises, which run raises again, as s
// shows them to a client. The OpenTelemetry SDK's End records a panic it
// recovers with the panic's text, so End must not run as a deferred call
// of its own while the panic unwinds.
func run(ctx context.Context, s *fastmcp.Server, span trace.Span, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	defer func() {
		if p := recover(); p != nil {
			recordError(s, span, req, fmt.Errorf("fastmcp: the request panicked: %v", p))
			span.End()
			panic(p)
		}
	}()
	res, err := next(ctx, method, req)
	if err != nil {
		recordError(s, span, req, err)
	}
	span.End()
	return res, err
}

// traceRoute adds the resolved component's attributes to span and runs
// next, recording its failure on span.
func traceRoute(ctx context.Context, s *fastmcp.Server, span trace.Span, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if span.IsRecording() {
		span.SetAttributes(resolve(ctx, req).attrs...)
	}
	return run(context.WithValue(ctx, routeSpanKey{}, span), s, span, method, req, next)
}

// propagated returns ctx with the trace context of the request's _meta
// applied, once per request, for ModePropagationOnly: what a handler
// records then joins the caller's trace.
func propagated(ctx context.Context, req mcp.Request) context.Context {
	if ctx.Value(propagatedKey{}) != nil {
		return ctx
	}
	if extracted, ok := extractMeta(ctx, metaOf(req)); ok {
		ctx = extracted
	}
	return context.WithValue(ctx, propagatedKey{}, true)
}

// parentOf returns the context to start the request's SERVER span in and
// the span's links, as Python's _get_parent_trace_context does. The span
// _meta names is the parent; a different span current in ctx, such as an
// HTTP server span, is linked. Without a parent in _meta, the span
// current in ctx, if any, is the parent.
func parentOf(ctx context.Context, req mcp.Request) (context.Context, []trace.Link) {
	extracted, ok := extractMeta(ctx, metaOf(req))
	if !ok {
		return ctx, nil
	}
	ambient := trace.SpanContextFromContext(ctx)
	parent := trace.SpanContextFromContext(extracted)
	if !ambient.IsValid() || (ambient.TraceID() == parent.TraceID() && ambient.SpanID() == parent.SpanID()) {
		return extracted, nil
	}
	link := trace.Link{SpanContext: ambient}
	if fastmcp.Transport(ctx) == transportHTTP {
		link.Attributes = []attribute.KeyValue{keyLinkKind.String(linkKindHTTPAmbient)}
	}
	return extracted, []trace.Link{link}
}
