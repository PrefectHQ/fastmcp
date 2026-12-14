package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type AddArgs struct {
	A int `json:"a" jsonschema:"The first number"`
	B int `json:"b,omitempty" jsonschema:"The second number" default:"1"`
}

type Sum struct {
	Sum int `json:"sum"`
}

func ExampleAddTool() {
	s := fastmcp.New("calculator")
	fastmcp.AddTool(s, "add", func(_ context.Context, in AddArgs) (Sum, error) {
		return Sum{Sum: in.A + in.B}, nil
	}, fastmcp.Description("Add two numbers."), fastmcp.ReadOnly())

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[Sum](ctx, c, "add", map[string]any{"a": 2})
	fmt.Println(got.Sum, err)
	_ = c.Close()
	// Output: 3 <nil>
}

type SearchNotesArgs struct {
	Query string `json:"query" jsonschema:"Words to search for"`
	Limit int    `json:"limit,omitempty" jsonschema:"Most notes to return" default:"10"`
	Sort  string `json:"sort,omitempty" jsonschema:"Order of the results" enum:"newest,oldest" default:"newest"`
}

type NoteMatch struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type NoteMatches struct {
	Notes    []NoteMatch `json:"notes"`
	Complete bool        `json:"complete" jsonschema:"False when more notes match than limit"`
}

func searchNotes(_ context.Context, in SearchNotesArgs) (NoteMatches, error) {
	if in.Query == "" {
		return NoteMatches{}, fastmcp.Errorf("query must not be empty")
	}
	return NoteMatches{Notes: []NoteMatch{{ID: "1", Title: "Hello, " + in.Query}}, Complete: true}, nil
}

func ExampleAddTool_structured() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes,
		fastmcp.Description("Search notes by text. Returns at most limit notes."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "search_notes", map[string]any{"query": "world"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.StructuredContent)
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output:
	// map[complete:true notes:[map[id:1 title:Hello, world]]]
	// {"notes":[{"id":"1","title":"Hello, world"}],"complete":true}
}

type RolloutArgs struct {
	Region string `json:"region" jsonschema:"Where to deploy" mcpheader:"Region"`
	Image  string `json:"image" jsonschema:"What to deploy"`
}

func ExampleAddTool_header() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", func(_ context.Context, a RolloutArgs) (string, error) {
		return "deployed " + a.Image + " to " + a.Region, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	schema, err := json.Marshal(tools[0].InputSchema)
	if err != nil {
		log.Fatal(err)
	}
	var parsed struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &parsed); err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(parsed.Properties["region"]))
	_ = c.Close()
	// Output: {"description":"Where to deploy","type":"string","x-mcp-header":"Region"}
}

func ExampleAddTool_schema() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	schema, err := json.MarshalIndent(tools[0].InputSchema, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(schema))
	_ = c.Close()
	// Output:
	// {
	//   "additionalProperties": false,
	//   "properties": {
	//     "limit": {
	//       "default": 10,
	//       "description": "Most notes to return",
	//       "type": "integer"
	//     },
	//     "query": {
	//       "description": "Words to search for",
	//       "type": "string"
	//     },
	//     "sort": {
	//       "default": "newest",
	//       "description": "Order of the results",
	//       "enum": [
	//         "newest",
	//         "oldest"
	//       ],
	//       "type": "string"
	//     }
	//   },
	//   "required": [
	//     "query"
	//   ],
	//   "type": "object"
	// }
}

func ExampleAddTool_validation() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "search_notes", map[string]any{"query": "hi", "sort": "random"})
	var toolErr *client.ToolCallError
	fmt.Println(errors.As(err, &toolErr))
	fmt.Println(toolErr.Message)
	_ = c.Close()
	// Output:
	// true
	// invalid arguments: "sort" must be one of [newest oldest]
}

type GreetArgs struct {
	Name string `json:"name"`
}

func ExampleAddTool_text() {
	s := fastmcp.New("greeter")
	fastmcp.AddTool(s, "greet", func(_ context.Context, in GreetArgs) (string, error) {
		return "Hello, " + in.Name + "!", nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "greet", map[string]any{"name": "Ada"})
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text, res.StructuredContent)
	_ = c.Close()
	// Output: Hello, Ada! map[result:Hello, Ada!]
}

func ExampleToolOption() {
	readOnlyNotes := []fastmcp.ToolOption{fastmcp.ReadOnly(), fastmcp.Tags("notes")}

	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes,
		append(readOnlyNotes, fastmcp.Description("Search notes by text."))...)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Description, tools[0].Annotations.ReadOnlyHint, tools[0].Meta)
	_ = c.Close()
	// Output: Search notes by text. true map[fastmcp:map[tags:[notes]]]
}

func ExampleInputSchema() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "tag_note", func(_ context.Context, in map[string]any) (string, error) {
		return fmt.Sprintf("tagged %v with %v", in["id"], in["tag"]), nil
	}, fastmcp.InputSchema(&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"id":  {Type: "string"},
			"tag": {Type: "string", Pattern: "^[a-z]+$"},
		},
		Required: []string{"id", "tag"},
	}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "tag_note", map[string]any{"id": "7", "tag": "urgent"})
	fmt.Println(got, err)
	_, err = c.CallTool(ctx, "tag_note", map[string]any{"id": "7", "tag": "URGENT"})
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// tagged 7 with urgent <nil>
	// invalid arguments: "tag" must match the regular expression "^[a-z]+$"
}

func ExampleOutputSchema() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "count_notes", func(context.Context, struct{}) (map[string]int, error) {
		return map[string]int{"count": 42}, nil
	}, fastmcp.OutputSchema(&jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"count": {Type: "integer", Minimum: jsonschema.Ptr(0.0)}},
		Required:   []string{"count"},
	}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	schema, err := json.Marshal(tools[0].OutputSchema)
	fmt.Println(string(schema), err)
	_ = c.Close()
	// Output: {"properties":{"count":{"minimum":0,"type":"integer"}},"required":["count"],"type":"object"} <nil>
}

func ExampleReadOnly() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes, fastmcp.ReadOnly())

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Annotations.ReadOnlyHint)
	_ = c.Close()
	// Output: true
}

type DeleteNoteArgs struct {
	ID string `json:"id"`
}

func ExampleToolAnnotations() {
	destructive := true
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "delete_note", func(_ context.Context, in DeleteNoteArgs) (string, error) {
		return "deleted " + in.ID, nil
	}, fastmcp.ToolAnnotations(mcp.ToolAnnotations{DestructiveHint: &destructive, IdempotentHint: true}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	annotations, err := json.Marshal(tools[0].Annotations)
	fmt.Println(string(annotations), err)
	_ = c.Close()
	// Output: {"destructiveHint":true,"idempotentHint":true,"readOnlyHint":false} <nil>
}

func ExampleComponentOption() {
	team := fastmcp.Meta(map[string]any{"owner": "notes-team"})

	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes, team)
	fastmcp.AddPrompt(s, "summarize", func(context.Context, struct{}) (string, error) {
		return "Summarize my notes.", nil
	}, team)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Meta["owner"], prompts[0].Meta["owner"])
	_ = c.Close()
	// Output: notes-team notes-team
}

func ExampleDescription() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes,
		fastmcp.Description("Search notes by text. Returns at most limit notes, newest first."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Description)
	_ = c.Close()
	// Output: Search notes by text. Returns at most limit notes, newest first.
}

func ExampleTitle() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes, fastmcp.Title("Search notes"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Name, "is shown as", tools[0].Title)
	_ = c.Close()
	// Output: search_notes is shown as Search notes
}

func ExampleTags() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes, fastmcp.Tags("search", "notes"), fastmcp.Tags("notes"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Meta)
	_ = c.Close()
	// Output: map[fastmcp:map[tags:[notes search]]]
}

func ExampleMeta() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes,
		fastmcp.Meta(map[string]any{"owner": "docs-team", "cost": "low"}),
		fastmcp.Meta(map[string]any{"cost": "high"}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Meta)
	_ = c.Close()
	// Output: map[cost:high fastmcp:map[tags:[]] owner:docs-team]
}

func ExampleText() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "note_title", func(context.Context, struct{}) (*mcp.TextContent, error) {
		return fastmcp.Text("Meeting notes"), nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "note_title", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output: Meeting notes
}

func ExampleImage() {
	pixel := []byte("\x89PNG\r\n\x1a\n")
	s := fastmcp.New("charts")
	fastmcp.AddTool(s, "chart", func(context.Context, struct{}) (*mcp.ImageContent, error) {
		return fastmcp.Image(pixel, "image/png"), nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "chart", nil)
	if err != nil {
		log.Fatal(err)
	}
	image, _ := res.Content[0].(*mcp.ImageContent)
	fmt.Println(image.MIMEType, len(image.Data))
	_ = c.Close()
	// Output: image/png 8
}

func ExampleAudio() {
	clip := []byte("RIFF....WAVE")
	s := fastmcp.New("speech")
	fastmcp.AddTool(s, "say", func(context.Context, struct{}) (*mcp.AudioContent, error) {
		return fastmcp.Audio(clip, "audio/wav"), nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "say", nil)
	if err != nil {
		log.Fatal(err)
	}
	audio, _ := res.Content[0].(*mcp.AudioContent)
	fmt.Println(audio.MIMEType, len(audio.Data))
	_ = c.Close()
	// Output: audio/wav 12
}

func ExampleFile() {
	s := fastmcp.New("reports")
	fastmcp.AddTool(s, "export", func(context.Context, struct{}) ([]mcp.Content, error) {
		return []mcp.Content{
			fastmcp.Text("Here is the report."),
			fastmcp.File("reports/q3 summary.md", []byte("# Q3\n"), "text/markdown"),
			fastmcp.File("reports/q3.pdf", []byte("%PDF-1.7"), "application/pdf"),
		}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "export", nil)
	if err != nil {
		log.Fatal(err)
	}
	for _, block := range res.Content[1:] {
		embedded, _ := block.(*mcp.EmbeddedResource)
		file := embedded.Resource
		fmt.Printf("%s text=%q blob=%d bytes\n", file.URI, file.Text, len(file.Blob))
	}
	_ = c.Close()
	// Output:
	// file:///reports/q3%20summary.md text="# Q3\n" blob=0 bytes
	// file:///reports/q3.pdf text="" blob=8 bytes
}

func ExampleToolResult() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "summarize", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{
			Content:           []mcp.Content{fastmcp.Text("3 notes, 1 unread")},
			StructuredContent: map[string]int{"total": 3, "unread": 1},
			Meta:              mcp.Meta{"source": "cache"},
		}, nil
	}, fastmcp.OutputSchema(&jsonschema.Schema{Type: "object"}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "summarize", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	fmt.Println(res.StructuredContent, res.Meta["source"])
	_ = c.Close()
	// Output:
	// 3 notes, 1 unread
	// map[total:3 unread:1] cache
}
