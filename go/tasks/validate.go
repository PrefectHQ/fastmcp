package tasks

import (
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// validArguments reports whether args match tool's input schema, after
// the schema's defaults fill in what args leave out, as the call checks
// them. Arguments that do not match make no task: the call runs at once
// and answers with its own error, as Python FastMCP validates a call
// before it makes the task. A schema that does not resolve leaves the
// call to answer too.
func validArguments(tool *mcp.Tool, args json.RawMessage) bool {
	// The schema came from the tools list, as JSON.
	raw, _ := json.Marshal(tool.InputSchema)
	var schema jsonschema.Schema
	_ = json.Unmarshal(raw, &schema)
	resolved, err := schema.Resolve(nil)
	values := map[string]any{}
	if err != nil || len(args) > 0 && json.Unmarshal(args, &values) != nil {
		return false
	}
	_ = resolved.ApplyDefaults(&values)
	return resolved.Validate(values) == nil
}
