package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// headerTool has a string, an integer, a boolean, and a nested argument
// mirrored in headers, and a boolean schema property.
var headerTool = &mcp.Tool{Name: "deploy", InputSchema: map[string]any{
	"type": "object",
	"properties": map[string]any{
		"region":  map[string]any{"type": "string", "x-mcp-header": "Region"},
		"count":   map[string]any{"type": "integer", "x-mcp-header": "Count"},
		"dry":     map[string]any{"type": "boolean", "x-mcp-header": "Dry"},
		"extra":   true,
		"target":  map[string]any{"type": "object", "properties": map[string]any{"zone": map[string]any{"type": "string", "x-mcp-header": "Zone"}}},
		"ignored": false,
	},
}}

// headerCall returns a tools/call for headerTool with args and HTTP
// headers.
func headerCall(args string, header http.Header) *mcp.CallToolRequest {
	h := http.Header{protocolVersionHeader: {"2026-07-28"}}
	for k, v := range header {
		h[k] = v
	}
	return &mcp.CallToolRequest{
		Extra:  &mcp.RequestExtra{Header: h},
		Params: &mcp.CallToolParamsRaw{Name: "deploy", Arguments: json.RawMessage(args)},
	}
}

func TestCheckParamHeaders(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args   string
		header http.Header
		ok     bool
	}{
		"nothing mirrored":          {`{}`, nil, true},
		"matching string":           {`{"region":"us"}`, http.Header{"Mcp-Param-Region": {"us"}}, true},
		"base64 string":             {`{"region":"ü"}`, http.Header{"Mcp-Param-Region": {"=?base64?w7w=?="}}, true},
		"unwrapped base64 marker":   {`{"region":"=?base64?x"}`, http.Header{"Mcp-Param-Region": {"=?base64?x"}}, true},
		"bad base64":                {`{"region":"x"}`, http.Header{"Mcp-Param-Region": {"=?base64?!!?="}}, false},
		"control character":         {`{"region":"x"}`, http.Header{"Mcp-Param-Region": {"a\x01"}}, false},
		"mismatched string":         {`{"region":"us"}`, http.Header{"Mcp-Param-Region": {"eu"}}, false},
		"missing header":            {`{"region":"us"}`, nil, false},
		"repeated header":           {`{"region":"us"}`, http.Header{"Mcp-Param-Region": {"us", "us"}}, false},
		"header for absent value":   {`{}`, http.Header{"Mcp-Param-Region": {"us"}}, false},
		"null value, no header":     {`{"region":null}`, nil, true},
		"integer":                   {`{"count":42}`, http.Header{"Mcp-Param-Count": {"42.0"}}, true},
		"wrong integer":             {`{"count":42}`, http.Header{"Mcp-Param-Count": {"43"}}, false},
		"integer from text":         {`{"count":42}`, http.Header{"Mcp-Param-Count": {"forty"}}, false},
		"fraction in body":          {`{"count":4.5}`, http.Header{"Mcp-Param-Count": {"4.5"}}, false},
		"boolean":                   {`{"dry":true}`, http.Header{"Mcp-Param-Dry": {"true"}}, true},
		"wrong boolean":             {`{"dry":true}`, http.Header{"Mcp-Param-Dry": {"false"}}, false},
		"object in a header field":  {`{"region":{"a":1}}`, http.Header{"Mcp-Param-Region": {"x"}}, false},
		"nested":                    {`{"target":{"zone":"a"}}`, http.Header{"Mcp-Param-Zone": {"a"}}, true},
		"nested under a non-object": {`{"target":"flat"}`, nil, true},
		"nested and missing":        {`{"target":{"zone":"a"}}`, nil, false},
		"arguments not an object":   {`[1]`, nil, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := checkParamHeaders(headerCall(c.args, c.header), headerTool)

			rpcErr, isRPC := errors.AsType[*jsonrpc.Error](err)
			if c.ok != (err == nil) || (err != nil && (!isRPC || rpcErr.Code != mcp.CodeHeaderMismatch)) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestCheckParamHeadersSkipsRequestsWithoutHTTPHeaders(t *testing.T) {
	t.Parallel()
	cases := map[string]*mcp.CallToolRequest{
		"no extra":            {Params: &mcp.CallToolParamsRaw{Name: "deploy", Arguments: json.RawMessage(`{"region":"us"}`)}},
		"no protocol version": {Extra: &mcp.RequestExtra{Header: http.Header{}}, Params: &mcp.CallToolParamsRaw{Name: "deploy", Arguments: json.RawMessage(`{"region":"us"}`)}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := checkParamHeaders(req, headerTool); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHeaderBindingsOfSchemasWithoutProperties(t *testing.T) {
	t.Parallel()
	cases := map[string]any{
		"unmarshalable": map[string]any{"bad": make(chan int)},
		"not an object": []int{1},
		"no properties": map[string]any{"type": "object"},
	}
	for name, schema := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := headerBindings(schema); len(got) != 0 {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestRefuseWithStatusFillsTheSlotInTheContext(t *testing.T) {
	t.Parallel()
	ctx, slot := withStatusSlot(context.Background())
	errMismatch := errors.New("mismatch")

	err := refuseWithStatus(ctx, http.StatusBadRequest, errMismatch)
	withoutSlot := refuseWithStatus(context.Background(), http.StatusBadRequest, errMismatch)

	if !errors.Is(err, errMismatch) || !errors.Is(withoutSlot, errMismatch) || slot.get() != http.StatusBadRequest {
		t.Fatalf("err %v, status %d", err, slot.get())
	}
}
