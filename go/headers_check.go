package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// nameHeader is the header that mirrors the name a named request acts on,
// such as the event type of an events/poll.
const nameHeader = "Mcp-Name"

// CheckRequestHeaders checks the Streamable HTTP headers of the request
// in ctx against its params, for a custom method that names what it acts
// on, as go-sdk checks a tools/call's (SEP-2243): Mcp-Name must equal
// name, and each Mcp-Param-* header must mirror the argument that
// inputSchema marks with x-mcp-header. inputSchema is a JSON Schema in any
// form that marshals to JSON, or nil for none; arguments is the request's
// arguments object, or nil.
//
// When they disagree, it returns a HeaderMismatch (-32020) *jsonrpc.Error,
// which the server answers with HTTP status 400, as Python FastMCP does. A
// request over stdio or in memory, or one without an Mcp-Protocol-Version
// header, has nothing to check, and CheckRequestHeaders returns nil.
func CheckRequestHeaders(ctx context.Context, name string, inputSchema any, arguments json.RawMessage) error {
	header := AllHeaders(ctx)
	if header.Get(protocolVersionHeader) == "" {
		return nil
	}
	if err := checkNameHeader(header, name); err != nil {
		return refuseWithStatus(ctx, http.StatusBadRequest, mismatch(err.Error()))
	}
	var args map[string]json.RawMessage
	_ = json.Unmarshal(arguments, &args)
	for _, b := range headerBindings(inputSchema) {
		if err := checkParamHeader(header, args, b); err != nil {
			return refuseWithStatus(ctx, http.StatusBadRequest, mismatch(err.Error()))
		}
	}
	return nil
}

// checkNameHeader checks that the one Mcp-Name header, once decoded,
// equals name.
func checkNameHeader(header http.Header, name string) error {
	values := header.Values(nameHeader)
	if len(values) != 1 {
		return errors.New(nameHeader + " header must appear once")
	}
	value, ok := decodeHeaderValue(values[0])
	if !ok || value != name {
		return errors.New(nameHeader + " header does not match the request's name")
	}
	return nil
}

func mismatch(msg string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: mcp.CodeHeaderMismatch, Message: "header mismatch: " + msg}
}
