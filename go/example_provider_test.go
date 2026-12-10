package fastmcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// shoutProvider serves one tool, shout, that it builds on every request,
// as a provider backed by a remote server or a database would.
type shoutProvider struct{ fastmcp.BaseProvider }

func (shoutProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{
		Name:        "shout",
		Description: "Repeat the text in capitals.",
		InputSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"text": {Type: "string"}}},
	}}, nil
}

func (shoutProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "shout" {
		return nil, false, nil
	}
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return nil, true, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.ToUpper(args.Text)}}}, true, nil
}

func ExampleProvider() {
	s := fastmcp.New("loud")
	fastmcp.AddTool(s, "whisper", func(context.Context, struct{}) (string, error) { return "psst", nil })
	s.AddProvider(shoutProvider{})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, tool := range tools {
		fmt.Println(tool.Name)
	}
	res, err := c.CallTool(ctx, "shout", map[string]string{"text": "hello"})
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output:
	// shout
	// whisper
	// HELLO
}

func ExampleServer_AddProvider() {
	s := fastmcp.New("loud")
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}

	// Providers can be added while the server is serving.
	s.AddProvider(shoutProvider{})
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(tools), tools[0].Name)
	_ = c.Close()
	// Output: 1 shout
}

func ExampleBaseProvider() {
	s := fastmcp.New("loud")
	s.AddProvider(shoutProvider{})

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	// shoutProvider overrides only the tool methods, so BaseProvider
	// answers for prompts.
	prompts, err := c.ListPrompts(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(prompts))
	_ = c.Close()
	// Output: 0
}

func ExampleBaseProvider_ListTools() {
	tools, err := fastmcp.BaseProvider{}.ListTools(context.Background())
	fmt.Println(len(tools), err)
	// Output: 0 <nil>
}

func ExampleBaseProvider_CallTool() {
	_, served, err := fastmcp.BaseProvider{}.CallTool(context.Background(), &mcp.CallToolRequest{})
	fmt.Println(served, err)
	// Output: false <nil>
}

func ExampleBaseProvider_ListResources() {
	resources, err := fastmcp.BaseProvider{}.ListResources(context.Background())
	fmt.Println(len(resources), err)
	// Output: 0 <nil>
}

func ExampleBaseProvider_ListResourceTemplates() {
	templates, err := fastmcp.BaseProvider{}.ListResourceTemplates(context.Background())
	fmt.Println(len(templates), err)
	// Output: 0 <nil>
}

func ExampleBaseProvider_ReadResource() {
	_, served, err := fastmcp.BaseProvider{}.ReadResource(context.Background(), &mcp.ReadResourceRequest{})
	fmt.Println(served, err)
	// Output: false <nil>
}

func ExampleBaseProvider_ListPrompts() {
	prompts, err := fastmcp.BaseProvider{}.ListPrompts(context.Background())
	fmt.Println(len(prompts), err)
	// Output: 0 <nil>
}

func ExampleBaseProvider_GetPrompt() {
	_, served, err := fastmcp.BaseProvider{}.GetPrompt(context.Background(), &mcp.GetPromptRequest{})
	fmt.Println(served, err)
	// Output: false <nil>
}

func ExampleBaseProvider_Start() {
	fmt.Println(fastmcp.BaseProvider{}.Start(context.Background()))
	// Output: <nil>
}

func ExampleBaseProvider_Stop() {
	fmt.Println(fastmcp.BaseProvider{}.Stop(context.Background()))
	// Output: <nil>
}
