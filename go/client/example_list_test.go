package client_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type NoteParams struct {
	ID string `json:"id"`
}

type SummaryArgs struct {
	Topic string `json:"topic" jsonschema:"What the summary is about"`
}

// newNotes returns a server with one of each component a client lists.
func newNotes() *fastmcp.Server {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search", func(context.Context, struct{}) (string, error) {
		return "no notes yet", nil
	}, fastmcp.Description("Search notes by text."))
	fastmcp.AddResource(s, "config://theme", func(context.Context) (string, error) {
		return "dark", nil
	})
	fastmcp.AddResourceTemplate(s, "note://{id}", func(_ context.Context, p NoteParams) (string, error) {
		return "Note " + p.ID, nil
	})
	fastmcp.AddPrompt(s, "summarize", func(_ context.Context, a SummaryArgs) (string, error) {
		return "Summarize the notes about " + a.Topic + ".", nil
	})
	return s
}

func ExampleClient_ListTools() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, tool := range tools {
		fmt.Printf("%s: %s\n", tool.Name, tool.Description)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: search: Search notes by text.
}

func ExampleClient_ListResources() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	resources, err := c.ListResources(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range resources {
		fmt.Println(r.URI, r.MIMEType)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: config://theme text/plain
}

func ExampleClient_ListResourceTemplates() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	templates, err := c.ListResourceTemplates(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, t := range templates {
		fmt.Println(t.URITemplate)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: note://{id}
}

func ExampleClient_ListPrompts() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range prompts {
		for _, arg := range p.Arguments {
			fmt.Printf("%s(%s): %s, required %v\n", p.Name, arg.Name, arg.Description, arg.Required)
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: summarize(topic): What the summary is about, required true
}

func ExampleClient_ReadResource() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.ReadResource(ctx, "note://42")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: Note 42
}

func ExampleClient_GetPrompt() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.GetPrompt(ctx, "summarize", map[string]string{"topic": "Go"})
	if err != nil {
		log.Fatal(err)
	}
	msg := res.Messages[0]
	if text, ok := msg.Content.(*mcp.TextContent); ok {
		fmt.Println(msg.Role, text.Text)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: user Summarize the notes about Go.
}
