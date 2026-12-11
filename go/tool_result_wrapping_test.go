package fastmcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestNonObjectResultShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		add  func(*fastmcp.Server)
		want string
	}{
		{"boolean", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "value", func(context.Context, struct{}) (bool, error) { return true, nil })
		}, `{"content":[{"type":"text","text":"true"}],"structuredContent":{"result":true}}`},
		{"array", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "value", func(context.Context, struct{}) ([]string, error) { return []string{"a", "b"}, nil })
		}, `{"content":[{"type":"text","text":"[\"a\",\"b\"]"}],"structuredContent":{"result":["a","b"]}}`},
		{"nil pointer", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "value", func(context.Context, struct{}) (*int, error) { return nil, nil })
		}, `{"content":[],"structuredContent":{"result":null}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("tools")
			tc.add(s)
			cs := connect(t, s)

			res := callTool(t, cs, "value", nil)

			if got := resultJSON(t, res); got != tc.want {
				t.Fatalf("got %s", got)
			}
			if got := wireJSON(t, res.Meta["fastmcp"]); got != `{"wrap_result":true}` {
				t.Fatalf("meta %s", got)
			}
			tool := listedTool(t, cs, "value")
			if got := wireJSON(t, tool.OutputSchema); !strings.Contains(got, `"x-fastmcp-wrap-result":true`) {
				t.Fatalf("output schema %s", got)
			}
		})
	}
}

func TestObjectOutputSchemasStayUnwrapped(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		schema *jsonschema.Schema
	}{
		{"properties without type", &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{"count": {Type: "integer"}}}},
		{"nullable object", &jsonschema.Schema{Types: []string{"object", "null"}}},
		{"root defs reference", &jsonschema.Schema{Ref: "#/$defs/Value", Defs: map[string]*jsonschema.Schema{"Value": {Type: "object"}}}},
		{"root definitions reference", &jsonschema.Schema{Ref: "#/definitions/Value", Definitions: map[string]*jsonschema.Schema{"Value": {Type: "object"}}}},
		{"root property reference", &jsonschema.Schema{Ref: "#/properties/Value", Properties: map[string]*jsonschema.Schema{"Value": {Type: "object"}}}},
		{"escaped defs reference", &jsonschema.Schema{Ref: "#/$defs/A~1B", Defs: map[string]*jsonschema.Schema{"A/B": {Type: "object"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("tools")
			fastmcp.AddTool(s, "value", func(context.Context, struct{}) (map[string]int, error) {
				return map[string]int{"count": 2}, nil
			}, fastmcp.OutputSchema(tc.schema))
			cs := connect(t, s)

			res := callTool(t, cs, "value", nil)
			tool := listedTool(t, cs, "value")

			if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"{\"count\":2}"}],"structuredContent":{"count":2}}` {
				t.Fatalf("got %s", got)
			}
			if got := wireJSON(t, tool.OutputSchema); strings.Contains(got, `"x-fastmcp-wrap-result"`) {
				t.Fatalf("output schema %s", got)
			}
		})
	}
}

func TestWrappedOutputSchemaKeepsLocalDefinitionsAtTheRoot(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "value", func(context.Context, struct{}) ([]string, error) { return []string{"a"}, nil },
		fastmcp.OutputSchema(&jsonschema.Schema{
			Type: "array", Items: &jsonschema.Schema{Ref: "#/$defs/Item"},
			Defs: map[string]*jsonschema.Schema{"Item": {Type: "string"}},
		}))
	cs := connect(t, s)

	tool := listedTool(t, cs, "value")
	res := callTool(t, cs, "value", nil)

	if got := wireJSON(t, tool.OutputSchema); !strings.Contains(got, `"$defs":{"Item":{"type":"string"}}`) ||
		!strings.Contains(got, `"$ref":"#/$defs/Item"`) {
		t.Fatalf("output schema %s", got)
	}
	if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"[\"a\"]"}],"structuredContent":{"result":["a"]}}` {
		t.Fatalf("got %s", got)
	}
}

type brokenNumber int

func (brokenNumber) MarshalJSON() ([]byte, error) { return nil, errors.New("cannot encode number") }

func TestWrappedResultReportsSerializationErrors(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "value", func(context.Context, struct{}) (brokenNumber, error) { return 3, nil })

	res := callTool(t, connect(t, s), "value", nil)

	if !res.IsError || !strings.Contains(resultJSON(t, res), "cannot encode number") {
		t.Fatalf("got %s", resultJSON(t, res))
	}
}

type brokenObject struct{ Value int }

func (brokenObject) MarshalJSON() ([]byte, error) { return nil, errors.New("cannot encode object") }

func TestObjectResultReportsSerializationErrors(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "value", func(context.Context, struct{}) (brokenObject, error) {
		return brokenObject{Value: 3}, nil
	}, fastmcp.OutputSchema(&jsonschema.Schema{Type: "object"}))
	cs := connect(t, s)

	res := callTool(t, cs, "value", nil)
	tool := listedTool(t, cs, "value")
	if !res.IsError || !strings.Contains(resultJSON(t, res), "cannot encode object") {
		t.Fatalf("got %s", resultJSON(t, res))
	}
	if got := wireJSON(t, tool.OutputSchema); got != `{"type":"object"}` {
		t.Fatalf("output schema %s", got)
	}
}

func TestExplicitNonObjectOutputSchemaIsWrapped(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "value", func(context.Context, struct{}) (string, error) { return "ok", nil },
		fastmcp.OutputSchema(&jsonschema.Schema{Type: "string"}))
	cs := connect(t, s)

	res := callTool(t, cs, "value", nil)
	tool := listedTool(t, cs, "value")

	if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"ok"}],"structuredContent":{"result":"ok"}}` {
		t.Fatalf("got %s", got)
	}
	if got := wireJSON(t, tool.OutputSchema); got != `{"properties":{"result":{"type":"string"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true}` {
		t.Fatalf("schema %s", got)
	}
}

func TestUnrestrictedOutputSchemaWrapsNonObjectResult(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "value", func(context.Context, struct{}) (bool, error) { return true, nil },
		fastmcp.OutputSchema(&jsonschema.Schema{}))
	cs := connect(t, s)

	tool := listedTool(t, cs, "value")
	res := callTool(t, cs, "value", nil)

	if got := wireJSON(t, tool.OutputSchema); !strings.Contains(got, `"x-fastmcp-wrap-result":true`) {
		t.Fatalf("output schema %s", got)
	}
	if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"true"}],"structuredContent":{"result":true}}` {
		t.Fatalf("got %s", got)
	}
}

func TestObjectResultHasNoWrapMarker(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "value", func(context.Context, struct{}) (map[string]int, error) {
		return map[string]int{"count": 2}, nil
	})
	cs := connect(t, s)

	res := callTool(t, cs, "value", nil)
	tool := listedTool(t, cs, "value")

	if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"{\"count\":2}"}],"structuredContent":{"count":2}}` {
		t.Fatalf("got %s", got)
	}
	if got := res.Meta["fastmcp"]; got != nil {
		t.Fatalf("meta %v", got)
	}
	if got := wireJSON(t, tool.OutputSchema); strings.Contains(got, `"x-fastmcp-wrap-result"`) {
		t.Fatalf("output schema %s", got)
	}
}
