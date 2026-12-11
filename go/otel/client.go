package otel

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// clientMethods holds the requests ClientMiddleware records, the ones
// Python FastMCP's client opens a span for, and whether each carries the
// trace context in its _meta. Python's client does not send it with the
// lists of tools, resources, templates, and prompts.
var clientMethods = map[string]bool{
	"tools/list":               false,
	"tools/call":               true,
	"resources/list":           false,
	"resources/read":           true,
	"resources/templates/list": false,
	"prompts/list":             false,
	"prompts/get":              true,
	"skills/list":              true,
	"skills/get":               true,
}

// ClientMiddleware returns SDK sending middleware that records a client's
// requests as CLIENT spans and sends the trace context in their _meta, as
// Python FastMCP's client does. Add it with [client.WithMiddleware]:
//
//	c, err := client.Connect(ctx, transport, client.WithMiddleware(otel.ClientMiddleware()))
//
// It records tool calls, resource reads, prompt gets, the skills methods,
// and the lists of tools, resources, templates, and prompts, each page of
// a list in its own span. A tool call is one span however many rounds of
// input the server asks for. A tool error result sets the span's status
// to Error, with error.type tool_error.
//
// Under [ModePropagationOnly], or with a context from [Suppress], it
// records no span but still sends the trace context of the span current
// in the request's context.
//
// Without [WithMode], it reads the mode from [ModeEnv], and panics when
// that holds anything but a mode.
func ClientMiddleware(opts ...Option) mcp.Middleware {
	c := newConfig(opts)
	tracer, mode := c.tracer(), c.tracingMode()
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			inject, traced := clientMethods[method]
			if !traced || mode == ModeOff {
				return next(ctx, method, req)
			}
			if mode.effective(ctx) == ModeNative {
				var span trace.Span
				ctx, span = tracer.Start(ctx, clientSpanName(method, req), trace.WithSpanKind(trace.SpanKindClient),
					trace.WithAttributes(clientAttributes(method, req)...))
				defer span.End()
				next = recordClient(span, next)
			}
			if inject {
				injectMeta(ctx, req.GetParams())
			}
			return next(ctx, method, req)
		}
	}
}

// clientSpanName returns the span's name: the method, followed by the
// name of the tool or prompt for a call or a get.
func clientSpanName(method string, req mcp.Request) string {
	switch p := req.GetParams().(type) {
	case *mcp.CallToolParams:
		return method + " " + p.Name
	case *mcp.GetPromptParams:
		return method + " " + p.Name
	}
	return method
}

// clientAttributes returns the attributes of Python's client_span: the
// method, the component key (the name or URI asked for, or empty for a
// list), and the tool, prompt, or resource. A 2026-07-28 connection has no
// session, so there is no mcp.session.id.
func clientAttributes(method string, req mcp.Request) []attribute.KeyValue {
	key := ""
	var extra []attribute.KeyValue
	switch p := req.GetParams().(type) {
	case *mcp.CallToolParams:
		key = p.Name
		extra = []attribute.KeyValue{keyToolName.String(p.Name), keyOperationName.String(operationExecuteTool)}
	case *mcp.GetPromptParams:
		key = p.Name
		extra = []attribute.KeyValue{keyPromptName.String(p.Name)}
	case *mcp.ReadResourceParams:
		key = p.URI
		extra = []attribute.KeyValue{keyResourceURI.String(p.URI)}
	case *skills.GetParams:
		key = p.URI
		extra = []attribute.KeyValue{keyResourceURI.String(p.URI)}
	}
	return append([]attribute.KeyValue{keyMethod.String(method), keyComponentKey.String(key)}, extra...)
}

// recordClient returns next, recording on span how the request failed: a
// JSON-RPC error by its code, any other error by its Go type, and a tool
// error result as tool_error with the result's first text.
func recordClient(span trace.Span, next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if !span.IsRecording() {
			return res, err
		}
		if err != nil {
			// The message of a JSON-RPC error is the server's, without the
			// SDK's prefix, as Python records it.
			errorType, message := fmt.Sprintf("%T", err), err.Error()
			if rpc, ok := errors.AsType[*jsonrpc.Error](err); ok {
				errorType, message = strconv.FormatInt(rpc.Code, 10), rpc.Message
				span.SetAttributes(keyResponseStatus.String(errorType))
			}
			span.SetAttributes(keyErrorType.String(errorType))
			fail(span, errorType, message)
			return res, err
		}
		if r, ok := res.(*mcp.CallToolResult); ok && r != nil && r.IsError {
			span.SetAttributes(keyErrorType.String(errorTypeTool))
			span.SetStatus(codes.Error, firstText(r))
		}
		return res, nil
	}
}
