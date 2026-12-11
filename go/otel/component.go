package otel

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// componentTypes holds the methods whose route renames the request's span,
// the ones Python FastMCP opens server_span for, with the component type
// each reports.
var componentTypes = map[string]string{
	"tools/list":               "tool",
	"tools/call":               "tool",
	"resources/list":           "resource",
	"resources/read":           "resource",
	"resources/templates/list": "resource_template",
	"prompts/list":             "prompt",
	"prompts/get":              "prompt",
}

// routeSpan returns the name and the attributes of the span for a route,
// Python's server_span name and _build_server_span_attrs: the component
// key is the name or URI the client asked for, which resolve replaces
// with the component's own key.
func routeSpan(ctx context.Context, s *fastmcp.Server, method, componentType string, req mcp.Request) (string, []attribute.KeyValue) {
	name, key := method, ""
	var extra []attribute.KeyValue
	switch r := req.(type) {
	case *mcp.CallToolRequest:
		key = r.Params.Name
		name = method + " " + key
		extra = []attribute.KeyValue{keyToolName.String(key), keyOperationName.String(operationExecuteTool)}
	case *mcp.ReadResourceRequest:
		key = r.Params.URI
		extra = []attribute.KeyValue{keyResourceURI.String(key)}
	case *mcp.GetPromptRequest:
		key = r.Params.Name
		name = method + " " + key
		extra = []attribute.KeyValue{keyPromptName.String(key)}
	}
	attrs := make([]attribute.KeyValue, 0, 16)
	attrs = append(attrs, keyMethod.String(method), keyServerName.String(s.Name()),
		keyComponentType.String(componentType), keyComponentKey.String(key))
	attrs = requestAttributes(ctx, req, attrs)
	return name, append(attrs, extra...)
}

// A resolution is the component a request reaches, as the attributes
// Python's get_span_attributes adds once the component is found. The
// provider is LocalProvider until a mounted server serves the request,
// when inside replaces it.
type resolution struct {
	attrs []attribute.KeyValue
	found bool
	// original is the delegate.original_* attribute naming the component
	// in its own server, which a parent's span reports when it delegates.
	original attribute.KeyValue
}

// resolve finds the component req asks for in the server whose routing
// ctx is in. A list request, and a request for a component the server does
// not serve, resolve to nothing.
func resolve(ctx context.Context, req mcp.Request) resolution {
	ctx = context.WithValue(ctx, lookupKey{}, true)
	switch r := req.(type) {
	case *mcp.CallToolRequest:
		if _, ok := fastmcp.LookupTool(ctx, r.Params.Name); ok {
			return resolved("tool", "tool:"+r.Params.Name+"@", keyOriginalName.String(r.Params.Name))
		}
	case *mcp.ReadResourceRequest:
		if _, ok := fastmcp.LookupResource(ctx, r.Params.URI); ok {
			return resolved("resource", "resource:"+r.Params.URI+"@", keyOriginalURI.String(r.Params.URI))
		}
		if t, ok := fastmcp.LookupResourceTemplate(ctx, r.Params.URI); ok {
			return resolved("resource_template", "template:"+t.URITemplate+"@", keyOriginalTemplate.String(t.URITemplate))
		}
	case *mcp.GetPromptRequest:
		if _, ok := fastmcp.LookupPrompt(ctx, r.Params.Name); ok {
			return resolved("prompt", "prompt:"+r.Params.Name+"@", keyOriginalName.String(r.Params.Name))
		}
	}
	return resolution{}
}

func resolved(componentType, key string, original attribute.KeyValue) resolution {
	return resolution{
		attrs: []attribute.KeyValue{
			keyComponentType.String(componentType), keyComponentKey.String(key), keyProviderType.String(providerLocal),
		},
		found:    true,
		original: original,
	}
}

// callTarget returns the name or URI a call, read, or get asks for, and
// whether req is one of those.
func callTarget(req mcp.Request) (string, bool) {
	switch r := req.(type) {
	case *mcp.CallToolRequest:
		return r.Params.Name, true
	case *mcp.ReadResourceRequest:
		return r.Params.URI, true
	case *mcp.GetPromptRequest:
		return r.Params.Name, true
	}
	return "", false
}
