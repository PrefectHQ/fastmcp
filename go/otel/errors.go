package otel

import (
	"errors"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// errorTypeTool is the error.type of a tool that failed.
const errorTypeTool = "tool_error"

// recordError records on span err, an error that s's middleware chain or
// routing returned for req, as s shows it to a client: a JSON-RPC error by
// its code, as error.type and rpc.response.status_code, and a failed tool
// as tool_error, with the message the client receives. A tool error
// result that a tool or middleware returned without an error is not a
// failure, as in Python.
func recordError(s *fastmcp.Server, span trace.Span, req mcp.Request, err error) {
	if !span.IsRecording() {
		return
	}
	res, shown := s.ErrorResponse(req, err)
	if shown != nil {
		code := strconv.FormatInt(codeOf(shown), 10)
		span.SetAttributes(keyErrorType.String(code), keyResponseStatus.String(code))
		fail(span, code, shown.Error())
		return
	}
	if r, ok := res.(*mcp.CallToolResult); ok && r != nil {
		span.SetAttributes(keyErrorType.String(errorTypeTool))
		fail(span, errorTypeTool, firstText(r))
	}
}

// fail sets span's status to Error with message and adds the exception
// event Python's record_exception adds. Go errors have no class, so the
// event's exception.type is the span's error.type.
func fail(span trace.Span, errorType, message string) {
	span.AddEvent("exception", trace.WithAttributes(
		keyExceptionType.String(errorType), keyExceptionMessage.String(message)))
	span.SetStatus(codes.Error, message)
}

// codeOf returns the JSON-RPC code the SDK sends for err, an error the
// server sends: the code of the *jsonrpc.Error it wraps, or the internal
// error code.
func codeOf(err error) int64 {
	if rpc, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return rpc.Code
	}
	return jsonrpc.CodeInternalError
}

// firstText returns the text of the result's first content block, or ""
// when that block is not text, as Python's client records a tool error.
func firstText(r *mcp.CallToolResult) string {
	if len(r.Content) == 0 {
		return ""
	}
	if text, ok := r.Content[0].(*mcp.TextContent); ok {
		return text.Text
	}
	return ""
}
