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
	// maxSafeInteger is the largest integer a JSON number holds exactly
	// as an IEEE-754 double, which SEP-2243 limits header integers to.
	maxSafeInteger = 1<<53 - 1
)

// headerProperty is the part of an input schema property that the header
// check reads.
type headerProperty struct {
	Header     string                    `json:"x-mcp-header"`
	Properties map[string]headerProperty `json:"properties"`
}

// UnmarshalJSON reads a boolean schema, such as "extra": true, as a
// property with no header.
func (p *headerProperty) UnmarshalJSON(data []byte) error {
	if b := bytes.TrimSpace(data); bytes.Equal(b, []byte("true")) || bytes.Equal(b, []byte("false")) {
		*p = headerProperty{}
		return nil
	}
	type plain headerProperty
	return json.Unmarshal(data, (*plain)(p))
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
// x-mcp-header. A request without HTTP headers, over stdio or in memory,
// or without a protocol version header, is not checked, as go-sdk does not
// check it.
func checkParamHeaders(req *mcp.CallToolRequest, tool *mcp.Tool) error {
	if req.Extra == nil || req.Extra.Header.Get(protocolVersionHeader) == "" {
		return nil
	}
	bindings := headerBindings(tool.InputSchema)
	if len(bindings) == 0 {
		return nil
	}
	var args map[string]json.RawMessage
	_ = json.Unmarshal(req.Params.Arguments, &args)
	for _, b := range bindings {
		if err := checkParamHeader(req.Extra.Header, args, b); err != nil {
			return &jsonrpc.Error{Code: mcp.CodeHeaderMismatch, Message: "header mismatch: " + err.Error()}
		}
	}
	return nil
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
		return fmt.Errorf("%s header contains invalid characters or Base64", name)
	}
	if !headerMatches(value, raw) {
		return fmt.Errorf("%s header value %q does not match body value", name, values[0])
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
	for i := range len(v) {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return "", false
		}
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

// headerMatches reports whether a decoded header value mirrors raw, a JSON
// string, boolean, or integer. Integers compare as numbers, so "42.0"
// matches 42. Any other JSON value matches nothing.
func headerMatches(value string, raw json.RawMessage) bool {
	// raw came from decoding the arguments, so it decodes.
	var body any
	_ = json.Unmarshal(raw, &body)
	switch v := body.(type) {
	case string:
		return value == v
	case bool:
		return value == strconv.FormatBool(v)
	case float64:
		if v != math.Trunc(v) || math.Abs(v) > maxSafeInteger {
			return false
		}
		n, err := strconv.ParseFloat(value, 64)
		return err == nil && n == v
	}
	return false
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
