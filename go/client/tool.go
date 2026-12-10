package client

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// A ToolError is returned by [Client.CallTool] and [CallToolAs] when a
// tool's result has isError set.
type ToolError struct {
	// Tool is the name of the tool that was called.
	Tool string
	// Message is the text of the result's first content block, or a
	// generic message when that block is not text.
	Message string
	// Result is the whole result.
	Result *mcp.CallToolResult
}

// Error returns Message.
func (e *ToolError) Error() string { return e.Message }

// CallTool calls the named tool with args, which must marshal to a JSON
// object; nil sends no arguments. It returns a [*ToolError] when the result
// has isError set. When the server asks for input, the client answers with
// the [WithElicitation] handler and retries.
func (c *Client) CallTool(ctx context.Context, name string, args any) (*mcp.CallToolResult, error) {
	res, err := c.CallToolRaw(ctx, name, args)
	if err != nil {
		return nil, err
	}
	if res.IsError {
		msg := fmt.Sprintf("tool %q returned an error", name)
		if text, ok := firstText(res); ok {
			msg = text
		}
		return nil, &ToolError{Tool: name, Message: msg, Result: res}
	}
	return res, nil
}

// CallToolRaw is [Client.CallTool] without the isError check: a result
// with isError set is returned with a nil error.
func (c *Client) CallToolRaw(ctx context.Context, name string, args any) (*mcp.CallToolResult, error) {
	return c.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
}

// CallToolAs calls the named tool like [Client.CallTool] and decodes its
// structuredContent into a T. When T is string and the result has no
// structured content, it returns the text of the first content block.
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
	// The SDK decodes structuredContent into JSON values, which always
	// marshal.
	raw := must.Value(json.Marshal(res.StructuredContent))
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decoding the result of tool %q: %w", name, err)
	}
	return out, nil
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
