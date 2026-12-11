package client

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// A ToolCallError is returned by [Client.CallTool] and [CallToolAs] when a
// tool's result has isError set.
type ToolCallError struct {
	// Tool is the name of the tool that was called.
	Tool string
	// Message is the text of every text block of the result, one per line,
	// or a generic message that names the tool when the result has no text
	// block.
	Message string
	// Result is the whole result.
	Result *mcp.CallToolResult
}

// Error returns Message.
func (e *ToolCallError) Error() string { return e.Message }

// CallTool calls the named tool with args, which must marshal to a JSON
// object; nil sends no arguments. It returns a [*ToolCallError] when the result
// has isError set. When the server asks for input, the client answers with
// the [WithElicitationHandler] handler and retries.
//
// When the server runs the call as a background task, CallTool polls the
// task until it ends, answering its input requests with the
// [WithElicitationHandler] handler, and returns the call's result, as Python
// FastMCP's call_tool does; a task that failed or was cancelled returns a
// [*ToolCallError]. Use [Client.CallToolTask] to return as soon as the task
// starts.
func (c *Client) CallTool(ctx context.Context, name string, args any) (*mcp.CallToolResult, error) {
	res, err := c.CallToolRaw(ctx, name, args)
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, &ToolCallError{Tool: name, Message: errorMessage(name, res), Result: res}
	}
	return res, nil
}

// CallToolRaw is [Client.CallTool] without the isError check: a result
// with isError set is returned with a nil error.
func (c *Client) CallToolRaw(ctx context.Context, name string, args any) (*mcp.CallToolResult, error) {
	call := &rawCall{}
	res, err := c.session.CallTool(withRawCall(ctx, call), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, err
	}
	if task, ok := asTask(call.lastResult()); ok {
		return c.finishTaskWithin(ctx, task.ID)
	}
	return res, nil
}

// CallToolAs calls the named tool like [Client.CallTool] and decodes its
// structuredContent into a T. It unwraps a result marked by FastMCP as a
// non-object result. When T is string and the result has no structured
// content, it returns the text of the first content block.
func CallToolAs[T any](ctx context.Context, c *Client, name string, args any) (T, error) {
	var out T
	res, err := c.CallTool(ctx, name, args)
	if err != nil {
		return out, err
	}
	if res.StructuredContent == nil {
		text, isText := firstText(res)
		s, wantsString := any(&out).(*string)
		if !isText || !wantsString {
			return out, fmt.Errorf("tool %q returned no structured content to decode into %T", name, out)
		}
		*s = text
		return out, nil
	}
	structured := res.StructuredContent
	if meta, ok := res.Meta["fastmcp"].(map[string]any); ok && meta["wrap_result"] == true {
		wrapped, ok := structured.(map[string]any)
		if !ok {
			return out, fmt.Errorf("tool %q marked its result as wrapped without an object", name)
		}
		value, ok := wrapped["result"]
		if !ok {
			return out, fmt.Errorf("tool %q marked its result as wrapped without a result", name)
		}
		structured = value
	}
	// The SDK decodes structuredContent into JSON values, which always
	// marshal.
	raw := must.Value(json.Marshal(structured))
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decoding the result of tool %q: %w", name, err)
	}
	return out, nil
}

// errorMessage joins the text blocks of an error result, one per line. A
// result with no text block gets a message that names the tool.
func errorMessage(name string, res *mcp.CallToolResult) string {
	var lines []string
	for _, block := range res.Content {
		if text, ok := block.(*mcp.TextContent); ok {
			lines = append(lines, text.Text)
		}
	}
	if len(lines) == 0 {
		return fmt.Sprintf("tool %q returned an error", name)
	}
	return strings.Join(lines, "\n")
}

// firstText returns the text of the result's first content block when that
// block is text.
func firstText(res *mcp.CallToolResult) (string, bool) {
	if len(res.Content) == 0 {
		return "", false
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return "", false
	}
	return text.Text, true
}
