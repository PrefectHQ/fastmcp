package client_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type DeleteArgs struct {
	ID string `json:"id"`
}

type Confirm struct {
	Yes bool `json:"yes" jsonschema:"Delete the note"`
}

func ExampleWithElicitation() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "delete_note", func(ctx context.Context, in DeleteArgs) (string, error) {
		answer, err := fastmcp.Elicit[Confirm](ctx, "confirm", "Delete note "+in.ID+"?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value.Yes {
			return "kept " + in.ID, nil
		}
		return "deleted " + in.ID, nil
	})

	// The handler answers every question the server asks. A real client
	// shows req.Params.Message to the user and returns their answer.
	confirm := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", req.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(confirm))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "delete_note", DeleteArgs{ID: "7"})
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// asked: Delete note 7?
	// deleted 7 <nil>
}

type ImportArgs struct {
	Files int `json:"files"`
}

// newImporter returns a server whose import tool logs and reports progress
// once per file.
func newImporter() *fastmcp.Server {
	s := fastmcp.New("importer")
	fastmcp.AddTool(s, "import", func(ctx context.Context, in ImportArgs) (string, error) {
		for i := range in.Files {
			fastmcp.Logger(ctx).Info("imported", "file", i+1)
			fastmcp.Progress(ctx, float64(i+1), float64(in.Files), "")
		}
		return "done", nil
	})
	return s
}

func ExampleWithLogging() {
	// Log messages arrive on another goroutine, so the handler passes
	// them to the example through a channel.
	logs := make(chan *mcp.LoggingMessageRequest, 2)
	onLog := func(_ context.Context, req *mcp.LoggingMessageRequest) {
		logs <- req
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newImporter().InMemory(), client.WithLogging(onLog))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "import", ImportArgs{Files: 2}); err != nil {
		log.Fatal(err)
	}
	for range 2 {
		msg := (<-logs).Params
		// Data holds the record's message and attributes, and its time.
		if data, ok := msg.Data.(map[string]any); ok {
			fmt.Println(msg.Level, data["msg"], data["file"])
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// info imported 1
	// info imported 2
}

func ExampleWithProgress() {
	// Progress notifications arrive on another goroutine, so the handler
	// passes them to the example through a channel.
	progress := make(chan *mcp.ProgressNotificationClientRequest, 2)
	onProgress := func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
		progress <- req
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newImporter().InMemory(), client.WithProgress(onProgress))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "import", ImportArgs{Files: 2}); err != nil {
		log.Fatal(err)
	}
	for range 2 {
		p := (<-progress).Params
		fmt.Printf("%g of %g\n", p.Progress, p.Total)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 1 of 2
	// 2 of 2
}
