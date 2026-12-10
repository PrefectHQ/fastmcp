package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type ReviewArgs struct {
	Topic string `json:"topic" jsonschema:"What to review"`
	Depth int    `json:"depth,omitempty" jsonschema:"How many passes to make, 1 to 3" default:"1"`
}

func reviewNotes(_ context.Context, a ReviewArgs) (string, error) {
	return "Review the notes about " + a.Topic + " in " + strconv.Itoa(a.Depth) + " passes.", nil
}

func ExampleAddPrompt() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", reviewNotes, fastmcp.Description("Start a review of some notes."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.GetPrompt(ctx, "review", map[string]string{"topic": "errors", "depth": "2"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Description)
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	fmt.Println(res.Messages[0].Role, text.Text)
	_ = c.Close()
	// Output:
	// Start a review of some notes.
	// user Review the notes about errors in 2 passes.
}

func ExampleAddPrompt_arguments() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", reviewNotes)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, arg := range prompts[0].Arguments {
		fmt.Printf("%s required=%v: %s\n", arg.Name, arg.Required, arg.Description)
	}
	_, err = c.GetPrompt(ctx, "review", map[string]string{"topic": "errors", "depth": "deep"})
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// topic required=true: What to review
	// depth required=false: How many passes to make, 1 to 3
	// calling "prompts/get": argument "depth": invalid character 'd' looking for beginning of value
}

func ExampleAddPrompt_messages() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "rewrite", func(_ context.Context, a ReviewArgs) ([]*mcp.PromptMessage, error) {
		return []*mcp.PromptMessage{
			{Role: "user", Content: fastmcp.Text("Rewrite my notes about " + a.Topic + ".")},
			{Role: "assistant", Content: fastmcp.Text("Which notes should I start with?")},
		}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.GetPrompt(ctx, "rewrite", map[string]string{"topic": "Go"})
	if err != nil {
		log.Fatal(err)
	}
	for _, m := range res.Messages {
		text, _ := m.Content.(*mcp.TextContent)
		fmt.Println(m.Role+":", text.Text)
	}
	_ = c.Close()
	// Output:
	// user: Rewrite my notes about Go.
	// assistant: Which notes should I start with?
}

func ExamplePromptOption() {
	reviewing := []fastmcp.PromptOption{fastmcp.Title("Review"), fastmcp.Tags("review")}

	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", reviewNotes,
		append(reviewing, fastmcp.Description("Start a review of some notes."))...)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(prompts[0].Title, prompts[0].Description, prompts[0].Meta)
	_ = c.Close()
	// Output: Review Start a review of some notes. map[fastmcp:map[tags:[review]]]
}

func ExamplePromptResult() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", func(_ context.Context, a ReviewArgs) (*fastmcp.PromptResult, error) {
		return &fastmcp.PromptResult{
			Description: "A review of " + a.Topic,
			Messages: []*mcp.PromptMessage{
				{Role: "user", Content: fastmcp.Text("Review my notes about " + a.Topic + ".")},
			},
		}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.GetPrompt(ctx, "review", map[string]string{"topic": "testing"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Description)
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output:
	// A review of testing
	// Review my notes about testing.
}
