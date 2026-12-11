package fastmcp

import (
	"encoding/json"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// resultShape keeps the advertised schema and the converted wire result in
// agreement. MCP requires an object output schema even for a scalar result.
func resultShape[Out any](given *jsonschema.Schema) (func(Out) (*ToolResult, error), *schema.Schema, error) {
	convert, derive := resultConverter[Out]()
	output, err := buildSchema(given, derive)
	if err != nil || output == nil || derive == nil {
		return convert, output, err
	}
	if !isObjectOutput(output.JSON()) {
		output, err = wrappedOutputSchema(output)
	}
	if err == nil && output.JSON().Extra["x-fastmcp-wrap-result"] == true {
		convert = wrappedResult[Out]
	}
	return convert, output, err
}

func wrappedOutputSchema(output *schema.Schema) (*schema.Schema, error) {
	value := output.JSON()
	// A local reference in the value schema still points at the document root
	// after nesting, so its definitions must live on the wrapper.
	wrapped := &jsonschema.Schema{
		Type:        "object",
		Properties:  map[string]*jsonschema.Schema{"result": value},
		Required:    []string{"result"},
		Defs:        value.Defs,
		Definitions: value.Definitions,
		Extra:       map[string]any{"x-fastmcp-wrap-result": true},
	}
	value.Defs = nil
	value.Definitions = nil
	return schema.From(wrapped)
}

// isObjectOutput follows Python FastMCP's object test, including local JSON
// Pointers into nested schemas. A nullable object is still an object result.
func isObjectOutput(root *jsonschema.Schema) bool {
	raw, err := json.Marshal(root)
	if err != nil {
		return false
	}
	document, ok := must.Value(jsonValue(raw)).(map[string]any)
	if !ok {
		return false
	}
	current := document
	seen := map[string]bool{}
	for {
		if kind, ok := current["type"]; ok {
			kinds, isList := kind.([]any)
			if !isList {
				return kind == "object"
			}
			var types []any
			for _, t := range kinds {
				if t != "null" {
					types = append(types, t)
				}
			}
			return len(types) == 1 && types[0] == "object"
		}
		if _, ok := current["properties"]; ok {
			return true
		}
		ref, ok := current["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, "#/") || seen[ref] || len(seen) >= 100 {
			return false
		}
		seen[ref] = true
		var target any = document
		for _, segment := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			object, isObject := target.(map[string]any)
			if !isObject {
				return false
			}
			var exists bool
			target, exists = object[referenceName(segment)]
			if !exists {
				return false
			}
		}
		current, ok = target.(map[string]any)
		if !ok {
			return false
		}
	}
}

func referenceName(segment string) string {
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(segment)
}

func jsonValue(raw []byte) (any, error) {
	var value any
	err := json.Unmarshal(raw, &value)
	return value, err
}

func wrappedResult[Out any](v Out) (*ToolResult, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	content := []mcp.Content{}
	if string(raw) != "null" {
		text := string(raw)
		if len(raw) > 0 && raw[0] == '"' {
			text = must.Value(jsonString(raw))
		}
		content = append(content, Text(text))
	}
	return &ToolResult{
		Content:           content,
		StructuredContent: map[string]json.RawMessage{"result": raw},
		Meta:              mcp.Meta{"fastmcp": map[string]any{"wrap_result": true}},
	}, nil
}

// jsonString decodes JSON that json.Marshal has already produced, so it
// cannot fail while wrappedResult is constructing a text block.
func jsonString(raw []byte) (string, error) {
	var value string
	err := json.Unmarshal(raw, &value)
	return value, err
}
