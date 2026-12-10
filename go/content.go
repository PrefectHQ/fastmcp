package fastmcp

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolResult is the full result of a tool call. A tool that returns one
// sets every field itself: the wrapper sends it as it is, except that it
// seals the round state when InputRequests is set.
type ToolResult = mcp.CallToolResult

// ResourceResult is the full result of a resource read. A resource handler
// that returns one sets every field itself.
type ResourceResult = mcp.ReadResourceResult

// PromptResult is the full result of a prompt get. A prompt handler that
// returns one sets every field itself.
type PromptResult = mcp.GetPromptResult

// Text returns a text content block.
func Text(text string) *mcp.TextContent {
	return &mcp.TextContent{Text: text}
}

// Image returns an image content block holding data, whose type is
// mimeType, such as "image/png".
func Image(data []byte, mimeType string) *mcp.ImageContent {
	return &mcp.ImageContent{Data: data, MIMEType: mimeType}
}

// Audio returns an audio content block holding data, whose type is
// mimeType, such as "audio/wav".
func Audio(data []byte, mimeType string) *mcp.AudioContent {
	return &mcp.AudioContent{Data: data, MIMEType: mimeType}
}

// File returns an embedded resource block holding a file's contents, at
// the URI file:///name. The name is percent-encoded as a URL path, so a
// slash stays a slash, as in Python FastMCP. A text type, such as
// "text/markdown", sends data as text when it is valid UTF-8; any other
// file is sent as a base64 blob.
func File(name string, data []byte, mimeType string) *mcp.EmbeddedResource {
	contents := &mcp.ResourceContents{URI: "file:///" + (&url.URL{Path: name}).EscapedPath(), MIMEType: mimeType}
	if strings.HasPrefix(mimeType, "text/") && utf8.Valid(data) {
		contents.Text = string(data)
	} else {
		contents.Blob = data
	}
	return &mcp.EmbeddedResource{Resource: contents}
}
