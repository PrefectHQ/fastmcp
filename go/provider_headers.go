package fastmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// go-sdk checks the Mcp-Param-* headers of a tools/call over HTTP only for
// the tools in its own registry, before any handler runs. A provider's
// tools are not in it, so the routing checks their headers here, with the
// rules go-sdk applies (SEP-2243), so that a provider's or a mounted
// server's tool is held to what a local tool is.

const (
	protocolVersionHeader = "Mcp-Protocol-Version"
	paramHeaderPrefix     = "Mcp-Param-"
	base64Prefix          = "=?base64?"
	base64Suffix          = "?="
	// headerKeyword is the input schema keyword that binds a property to
	// an Mcp-Param-* header.
	headerKeyword = "x-mcp-header"
	// maxSafeInteger is the largest integer a JSON number holds exactly
	// as an IEEE-754 double, which SEP-2243 limits header integers to.
	maxSafeInteger = 1<<53 - 1
)

// headerProperty is the part of an input schema property that the header
// check reads.
type headerProperty struct {
	Header     string
	Properties map[string]headerProperty
}

// UnmarshalJSON reads the x-mcp-header and properties keywords by their
// exact names, as go-sdk does, so a keyword spelled in another case binds
// nothing. It reads a boolean schema, such as "extra": true, as a
// property with no header.
func (p *headerProperty) UnmarshalJSON(data []byte) error {
	*p = headerProperty{}
	if b := bytes.TrimSpace(data); bytes.Equal(b, []byte("true")) || bytes.Equal(b, []byte("false")) {
		return nil
	}
	var keywords map[string]json.RawMessage
	if err := json.Unmarshal(data, &keywords); err != nil {
		return err
	}
	if header, ok := keywords[headerKeyword]; ok {
		if err := json.Unmarshal(header, &p.Header); err != nil {
			return err
		}
	}
	if props, ok := keywords["properties"]; ok {
		return json.Unmarshal(props, &p.Properties)
	}
	return nil
}

// headerBinding is an argument, by its path of property names, and the
// header that mirrors it.
type headerBinding struct {
	path   []string
	header string
}

// headerBindings returns the x-mcp-header annotations of schema, an input
// schema in any form that marshals to JSON. A schema that does not read
// as an object has none.
func headerBindings(schema any) []headerBinding {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var root headerProperty
	if json.Unmarshal(raw, &root) != nil {
		return nil
	}
	return collectBindings(root.Properties, nil, nil)
}

func collectBindings(props map[string]headerProperty, prefix []string, out []headerBinding) []headerBinding {
	for name, prop := range props {
		path := append(append([]string(nil), prefix...), name)
		if prop.Header != "" {
			out = append(out, headerBinding{path, prop.Header})
		}
		out = collectBindings(prop.Properties, path, out)
	}
	return out
}

// checkParamHeaders returns a HeaderMismatch error when the Mcp-Param-*
// headers of req do not mirror the arguments that tool's schema marks with
// x-mcp-header, with go-sdk's message for each rule. A request without
// HTTP headers, over stdio or in memory, or without a protocol version
// header, is not checked, and neither is one whose arguments are not an
// object, as go-sdk does not check them.
func checkParamHeaders(req *mcp.CallToolRequest, tool *mcp.Tool) error {
	if req.Extra == nil || req.Extra.Header.Get(protocolVersionHeader) == "" {
		return nil
	}
	bindings := headerBindings(tool.InputSchema)
	if len(bindings) == 0 {
		return nil
	}
	args, ok := argumentsObject(req.Params.Arguments)
	if !ok {
		return nil
	}
	for _, b := range bindings {
		if err := checkParamHeader(req.Extra.Header, args, b); err != nil {
			return mismatch(err.Error())
		}
	}
	return nil
}

// argumentsObject returns a call's arguments by name, and false when they
// are given and are not an object. Absent or null arguments are none.
func argumentsObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var args map[string]json.RawMessage
	return args, len(raw) == 0 || json.Unmarshal(raw, &args) == nil
}

// checkParamHeader checks one binding's header against its argument.
func checkParamHeader(header http.Header, args map[string]json.RawMessage, b headerBinding) error {
	name := paramHeaderPrefix + b.header
	values := header.Values(name)
	if len(values) > 1 {
		return fmt.Errorf("%s header must not be repeated", name)
	}
	arg := strings.Join(b.path, ".")
	raw, found := argument(args, b.path)
	if !found || string(raw) == "null" {
		if len(values) == 1 {
			return fmt.Errorf("unexpected %s header for absent or null parameter %q", name, arg)
		}
		return nil
	}
	if len(values) == 0 {
		return fmt.Errorf("missing %s header for parameter %q", name, arg)
	}
	value, ok := decodeHeaderValue(values[0])
	if !ok {
		if !headerSafe(values[0]) {
			return fmt.Errorf("%s header contains invalid characters", name)
		}
		return fmt.Errorf("%s header contains invalid Base64 encoding", name)
	}
	body, primitive := headerPrimitive(raw)
	if !primitive {
		return fmt.Errorf("%s header present but body parameter %q is not a primitive type", name, arg)
	}
	if !headerMatches(value, body) {
		return fmt.Errorf("%s header value '%s' does not match body value", name, values[0])
	}
	return nil
}

// argument returns the raw value at path in args.
func argument(args map[string]json.RawMessage, path []string) (json.RawMessage, bool) {
	cur, ok := args[path[0]]
	for _, part := range path[1:] {
		if !ok {
			return nil, false
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(cur, &obj) != nil {
			return nil, false
		}
		cur, ok = obj[part]
	}
	return cur, ok
}

// decodeHeaderValue returns a header value with its =?base64?...?=
// wrapping removed, and false when it holds a character a header may not
// carry unencoded, or Base64 that does not decode.
func decodeHeaderValue(v string) (string, bool) {
	if !headerSafe(v) {
		return "", false
	}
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

// headerSafe reports whether v holds only visible ASCII, space, and tab,
// which is what a header value may carry unencoded.
func headerSafe(v string) bool {
	for i := range len(v) {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

// headerPrimitive returns the value raw holds, and whether it is one a
// header can mirror: a string, a boolean, or an integer that a JSON
// number holds exactly.
func headerPrimitive(raw json.RawMessage) (any, bool) {
	// raw came from decoding the arguments, so it decodes.
	var body any
	_ = json.Unmarshal(raw, &body)
	switch v := body.(type) {
	case string, bool:
		return v, true
	case float64:
		return v, v == math.Trunc(v) && math.Abs(v) <= maxSafeInteger
	}
	return nil, false
}

// headerMatches reports whether a decoded header value mirrors body, a
// primitive from headerPrimitive. Integers compare as numbers, so "42.0"
// matches 42.
func headerMatches(value string, body any) bool {
	switch v := body.(type) {
	case string:
		return value == v
	case bool:
		return value == strconv.FormatBool(v)
	}
	n, err := strconv.ParseFloat(value, 64)
	return err == nil && n == body
}

// statusKey keys the statusSlot of an HTTP request's context.
type statusKey struct{}

// A statusSlot records the HTTP status that the response to a request
// must have, when the routing refuses the request for a reason the
// protocol answers with a status of its own, such as a header mismatch,
// which is 400, and the JSON-RPC error code of the refusal. go-sdk sends a
// JSON-RPC error with 200, except for the few codes it maps itself, so the
// HTTP endpoint reads the slot when the SDK writes the response, and gives
// the status only to a response that is still the refusal's error:
// middleware may have answered the request otherwise since.
type statusSlot struct {
	mu     sync.Mutex
	status int
	code   int64
}

// withStatusSlot returns ctx with an empty slot, for the HTTP endpoint to
// put in each request's context.
func withStatusSlot(ctx context.Context) (context.Context, *statusSlot) {
	slot := &statusSlot{}
	return context.WithValue(ctx, statusKey{}, slot), slot
}

// get returns the recorded status, or 0.
func (s *statusSlot) get() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// refusal returns the recorded status and the refusal's JSON-RPC error
// code, which is 0 for an error that has none.
func (s *statusSlot) refusal() (int, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.code
}

// refuseWithStatus records status, and the code of err when it is a
// JSON-RPC error, in the slot in ctx, when there is one, and returns err.
func refuseWithStatus(ctx context.Context, status int, err error) error {
	if slot, ok := ctx.Value(statusKey{}).(*statusSlot); ok {
		var code int64
		if rpcErr, isRPC := errors.AsType[*jsonrpc.Error](err); isRPC {
			code = rpcErr.Code
		}
		slot.mu.Lock()
		slot.status, slot.code = status, code
		slot.mu.Unlock()
	}
	return err
}
