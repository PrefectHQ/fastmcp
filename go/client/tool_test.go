package client_test

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// returns makes a tool handler that returns res.
func returns(res *mcp.CallToolResult) mcp.ToolHandler {
	return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return res, nil }
}

func text(s string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: s}} }

// tools returns a client connected to a server with one tool for each
// shape of result.
func tools(t *testing.T) *client.Client {
	t.Helper()
	s := fastmcp.New("tools")
	addTool(s, "text", returns(&mcp.CallToolResult{Content: text("hello")}))
	addTool(s, "note", returns(&mcp.CallToolResult{
		Content:           text(`{"id":"7","title":"Hi"}`),
		StructuredContent: map[string]any{"id": "7", "title": "Hi"},
	}))
	addTool(s, "count", returns(&mcp.CallToolResult{Content: text("3"), StructuredContent: 3}))
	addTool(s, "image", returns(&mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"}}}))
	addTool(s, "empty", returns(&mcp.CallToolResult{}))
	addTool(s, "fails", returns(&mcp.CallToolResult{IsError: true, Content: text("query must not be empty")}))
	addTool(s, "fails-image", returns(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"}}}))
	addTool(s, "fails-twice", returns(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "first problem"}, &mcp.TextContent{Text: "second problem"}}}))
	addTool(s, "fails-mixed", returns(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{
		&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"}, &mcp.TextContent{Text: "after the image"},
		&mcp.TextContent{Text: "and more"},
	}}))
	addTool(s, "echo", func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: text(string(req.Params.Arguments))}, nil
	})
	return connect(t, s)
}

func TestCallToolReturnsTheResult(t *testing.T) {
	t.Parallel()
	c := tools(t)

	got, err := c.CallTool(t.Context(), "text", nil)

	if err != nil || textOf(got.Content[0]) != "hello" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCallToolSendsArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args any
		want string
	}{
		{"nil", nil, `{}`},
		{"map", map[string]any{"query": "hi"}, `{"query":"hi"}`},
		{"struct", struct {
			Query string `json:"query"`
		}{"hi"}, `{"query":"hi"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := client.CallToolAs[string](t.Context(), tools(t), "echo", tc.args)

			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestCallToolReturnsAToolErrorWhenIsErrorIsSet(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tool string
		want string
	}{
		{"fails", "query must not be empty"},
		{"fails-twice", "first problem\nsecond problem"},
		{"fails-mixed", "after the image\nand more"},
		{"fails-image", `tool "fails-image" returned an error`},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			_, err := tools(t).CallTool(t.Context(), tc.tool, nil)

			var toolErr *client.ToolCallError
			if !errors.As(err, &toolErr) || toolErr.Error() != tc.want || toolErr.Tool != tc.tool || !toolErr.Result.IsError {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestCallToolRawReturnsAnErrorResult(t *testing.T) {
	t.Parallel()

	got, err := tools(t).CallToolRaw(t.Context(), "fails", nil)

	if err != nil || !got.IsError {
		t.Fatalf("got %+v, %v", got, err)
	}
}

type note struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func TestCallToolAsDecodesStructuredContent(t *testing.T) {
	t.Parallel()

	got, err := client.CallToolAs[note](t.Context(), tools(t), "note", nil)

	if err != nil || got != (note{ID: "7", Title: "Hi"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCallToolAsDecodesAPrimitive(t *testing.T) {
	t.Parallel()

	got, err := client.CallToolAs[int](t.Context(), tools(t), "count", nil)

	if err != nil || got != 3 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestCallToolAsReturnsTextForAString(t *testing.T) {
	t.Parallel()

	got, err := client.CallToolAs[string](t.Context(), tools(t), "text", nil)

	if err != nil || got != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCallToolAsFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		call func(context.Context, *client.Client) error
		want string
	}{
		{"text into a struct", func(ctx context.Context, c *client.Client) error {
			_, err := client.CallToolAs[note](ctx, c, "text", nil)
			return err
		}, `tool "text" returned no structured content to decode into client_test.note`},
		{"image into a string", func(ctx context.Context, c *client.Client) error {
			_, err := client.CallToolAs[string](ctx, c, "image", nil)
			return err
		}, `tool "image" returned no structured content to decode into string`},
		{"nothing into a string", func(ctx context.Context, c *client.Client) error {
			_, err := client.CallToolAs[string](ctx, c, "empty", nil)
			return err
		}, `tool "empty" returned no structured content to decode into string`},
		{"object into a number", func(ctx context.Context, c *client.Client) error {
			_, err := client.CallToolAs[int](ctx, c, "note", nil)
			return err
		}, `decoding the result of tool "note": json: cannot unmarshal object into Go value of type int`},
		{"tool error", func(ctx context.Context, c *client.Client) error {
			_, err := client.CallToolAs[string](ctx, c, "fails", nil)
			return err
		}, "query must not be empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.call(t.Context(), tools(t))

			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
