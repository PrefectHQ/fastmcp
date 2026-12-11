package fastmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// minStandardHeadersVersion is the first protocol version whose requests
// carry the Mcp-Method, Mcp-Name, and Mcp-Param-* headers.
const minStandardHeadersVersion = "2026-07-28"

// screenParamHeaders returns r with its body and Mcp-Name header renamed
// to the reserved listChangedSentinel, when body is a tools/call that
// go-sdk would refuse for its Mcp-Param-* headers, of a tool added through
// [Server.MCP] that is disabled for the caller or that an [AuthMiddleware]
// denies the caller.
//
// The server's own tools are registered without their header bindings
// (see registeredTool), but a tool added through [Server.MCP] keeps its
// own, and go-sdk checks them before any handler runs. A mismatch would
// answer HeaderMismatch for a hidden tool where an unknown one gets
// "unknown tool", and tell the caller the tool exists. Under the reserved
// name the SDK finds no tool to check against, and dispatch puts the name
// back (see restoreScreenedName). If the tool has become visible by the
// time the call reaches the routing, the routing checks the headers
// itself (see checkOwnHeaders).
//
// Only a call that go-sdk would refuse for its Mcp-Param-* headers is
// renamed: one it refuses for another header, such as a mismatched
// Mcp-Name, is refused the same way for any name, so it is left as it is.
// The body is read with go-sdk's own decoder, so the screen reads the
// call the SDK reads.
func (s *Server) screenParamHeaders(r *http.Request, body []byte) *http.Request {
	call, params, ok := paramCheckedCall(r.Header, body)
	if !ok {
		return r
	}
	var name string
	_ = json.Unmarshal(params["name"], &name)
	ctx := r.Context()
	extra := &mcp.RequestExtra{Header: r.Header}
	tool, found := s.sdkTool(ctx, nil, extra, name)
	check := &mcp.CallToolRequest{Extra: extra, Params: &mcp.CallToolParamsRaw{Name: name, Arguments: params["arguments"]}}
	// A tool in the SDK's registry has no auth checks of its own, which
	// only the server's own tools have, and those bind no headers there.
	if !found || checkParamHeaders(check, tool) == nil || s.callableAs(ctx, extra, name, tool) {
		return r
	}
	params["name"], _ = json.Marshal(listChangedSentinel)
	call.Params, _ = json.Marshal(params)
	renamed, _ := jsonrpc.EncodeMessage(call)
	screened := r.Clone(context.WithValue(ctx, screenedKey{}, &screenedCall{server: s, name: name, nameHeader: r.Header.Get(nameHeader)}))
	screened.Body = readCloser{bytes.NewReader(renamed)}
	screened.ContentLength = int64(len(renamed))
	screened.Header.Set("Content-Length", strconv.Itoa(len(renamed)))
	screened.Header.Set(nameHeader, listChangedSentinel)
	return screened
}

// callableAs reports whether the caller in ctx may call tool, the SDK's
// tool by name, by that name: the server's transforms serve a tool by the
// name, which the visibility rules leave enabled and an [AuthMiddleware]
// does not deny, as the transforms serve it.
func (s *Server) callableAs(ctx context.Context, extra *mcp.RequestExtra, name string, tool *mcp.Tool) bool {
	if len(s.currentTransforms()) > 0 {
		served, found := s.transformedTool(ctx, s.sessionOr(nil), extra, name)
		return found && !s.middlewareDenies(ctx, served)
	}
	return !disabledItem(ctx, s, tool) && !s.middlewareDenies(ctx, tool)
}

// middlewareDenies reports whether an [AuthMiddleware] in the server's
// chain denies the request in ctx the tool.
func (s *Server) middlewareDenies(ctx context.Context, tool *mcp.Tool) bool {
	return slices.ContainsFunc(s.middlewareList(), func(m Middleware) bool {
		auth, ok := m.(*AuthMiddleware)
		return ok && !auth.allows(ctx, tool)
	})
}

// paramCheckedCall returns the request in body and its params when body
// is one tools/call that go-sdk would check the Mcp-Param-* headers of,
// given header: one whose protocol version uses the standard headers,
// whose Mcp-Method header is its method, and whose Mcp-Name header is its
// name. go-sdk checks none of a batch's headers.
func paramCheckedCall(header http.Header, body []byte) (*jsonrpc.Request, map[string]json.RawMessage, bool) {
	var batch []json.RawMessage
	if json.Unmarshal(body, &batch) == nil {
		return nil, nil, false
	}
	msg, err := jsonrpc.DecodeMessage(body)
	call, isRequest := msg.(*jsonrpc.Request)
	if err != nil || !isRequest || call.Method != "tools/call" {
		return nil, nil, false
	}
	version, method, nameValue := header.Values(protocolVersionHeader), header.Values("Mcp-Method"), header.Values(nameHeader)
	if len(version) != 1 || version[0] < minStandardHeadersVersion || len(method) != 1 || method[0] != call.Method || len(nameValue) != 1 {
		return nil, nil, false
	}
	var params map[string]json.RawMessage
	var name string
	if json.Unmarshal(call.Params, &params) != nil || json.Unmarshal(params["name"], &name) != nil {
		return nil, nil, false
	}
	decoded, ok := decodeNameHeader(nameValue[0])
	return call, params, ok && decoded == name
}

// decodeNameHeader decodes an Mcp-Name header value as go-sdk does: it
// removes =?base64?...?= wrapping, and checks nothing else.
func decodeNameHeader(v string) (string, bool) {
	encoded, ok := strings.CutPrefix(v, base64Prefix)
	if !ok {
		return v, true
	}
	encoded, ok = strings.CutSuffix(encoded, base64Suffix)
	if !ok {
		return v, true
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return string(decoded), err == nil
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

type screenedKey struct{}

// A screenedCall is a tools/call that screenParamHeaders renamed: the
// server whose endpoint received it, the tool it named, and its Mcp-Name
// header.
type screenedCall struct {
	server     *Server
	name       string
	nameHeader string
}

// restoreScreenedName returns req with the name and Mcp-Name header that
// screenParamHeaders took from it put back, when req is the renamed call
// that reached s.
func (s *Server) restoreScreenedName(ctx context.Context, req mcp.Request) mcp.Request {
	call, isCall := req.(*mcp.CallToolRequest)
	sc, screened := ctx.Value(screenedKey{}).(*screenedCall)
	if !isCall || !screened || sc.server != s || call.Params == nil || call.Params.Name != listChangedSentinel {
		return req
	}
	params := *call.Params
	params.Name = sc.name
	restored := *call
	restored.Params = &params
	// The endpoint renamed the call, so it came over HTTP, with headers.
	extra := *call.Extra
	extra.Header = call.Extra.Header.Clone()
	extra.Header.Set(nameHeader, sc.nameHeader)
	restored.Extra = &extra
	return &restored
}
