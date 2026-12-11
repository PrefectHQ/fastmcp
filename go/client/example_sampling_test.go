//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// newSummarizer returns a server whose tool asks the client's model for a
// one-line summary, using the SDK's input request.
func newSummarizer() *fastmcp.Server {
	s := fastmcp.New("summarizer")
	s.MCP().AddTool(&mcp.Tool{Name: "summarize", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		answer, ok := req.Params.InputResponses["summary"]
		if !ok {
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"summary": &mcp.CreateMessageParams{
				MaxTokens: 50,
				Messages:  []*mcp.SamplingMessage{{Role: "user", Content: &mcp.TextContent{Text: "Summarize the meeting."}}},
			}}}, nil
		}
		// The server decodes every sampling answer as one that may hold
		// several content blocks, whichever handler produced it.
		result, ok := answer.(*mcp.CreateMessageWithToolsResult)
		if !ok {
			return nil, fmt.Errorf("unexpected sampling answer %T", answer)
		}
		return &mcp.CallToolResult{Content: result.Content}, nil
	})
	return s
}

func ExampleWithSamplingHandler() {
	// The handler stands in for a model. A real client sends
	// messages to one and returns its answer.
	model := func(_ context.Context, messages []*mcp.SamplingMessage, _ *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
		if text, ok := messages[0].Content.(*mcp.TextContent); ok {
			fmt.Println("asked:", text.Text)
		}
		return &mcp.CreateMessageResult{
			Model:   "stub",
			Role:    "assistant",
			Content: &mcp.TextContent{Text: "Ship it on Friday."},
		}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newSummarizer().InMemory(), client.WithSamplingHandler(model))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "summarize", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// asked: Summarize the meeting.
	// Ship it on Friday. <nil>
}

func ExampleWithSamplingToolsHandler() {
	// The handler receives the tools the server offers the model, in
	// params.Tools, and may answer with several content blocks.
	model := func(context.Context, []*mcp.SamplingMessageV2, *mcp.CreateMessageWithToolsParams) (*mcp.CreateMessageWithToolsResult, error) {
		return &mcp.CreateMessageWithToolsResult{
			Model:   "stub",
			Role:    "assistant",
			Content: []mcp.Content{&mcp.TextContent{Text: "Ship it on Friday."}},
		}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newSummarizer().InMemory(), client.WithSamplingToolsHandler(model))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "summarize", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: Ship it on Friday. <nil>
}

// newRootLister returns a server whose tool lists the roots the client
// offers.
func newRootLister() *fastmcp.Server {
	s := fastmcp.New("rootlister")
	s.MCP().AddTool(&mcp.Tool{Name: "roots", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		answer, ok := req.Params.InputResponses["roots"].(*mcp.ListRootsResult)
		if !ok {
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"roots": &mcp.ListRootsParams{}}}, nil
		}
		var uris []string
		for _, root := range answer.Roots {
			uris = append(uris, root.URI)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(uris, " ")}}}, nil
	})
	return s
}

func ExampleWithRoots() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newRootLister().InMemory(),
		client.WithRoots(&mcp.Root{URI: "file:///home/me/notes", Name: "notes"}))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "roots", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: file:///home/me/notes <nil>
}

func ExampleClient_AddRoots() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newRootLister().InMemory(), client.WithRoots())
	if err != nil {
		log.Fatal(err)
	}
	if err = c.AddRoots(&mcp.Root{URI: "file:///home/me/notes", Name: "notes"}); err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "roots", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: file:///home/me/notes <nil>
}

func ExampleClient_RemoveRoots() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newRootLister().InMemory(),
		client.WithRoots(&mcp.Root{URI: "file:///home/me/notes", Name: "notes"}))
	if err != nil {
		log.Fatal(err)
	}
	c.RemoveRoots("file:///home/me/notes")
	got, err := client.CallToolAs[string](ctx, c, "roots", nil)
	fmt.Printf("%q %v\n", got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: "" <nil>
}

func ExampleErrRootNotFile() {
	_, err := client.Connect(context.Background(), newSummarizer().InMemory(),
		client.WithRoots(&mcp.Root{URI: "https://example.com/repo"}))
	fmt.Println(errors.Is(err, client.ErrRootNotFile))
	// Output: true
}
