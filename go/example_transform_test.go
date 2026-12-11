package fastmcp_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// versioned serves every tool under a v1_ prefix, and nothing by its old
// name. It changes tools only, and BaseTransform passes everything else
// through.
type versioned struct{ fastmcp.BaseTransform }

func (versioned) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	out := make([]*mcp.Tool, len(tools))
	for i, t := range tools {
		c := *t // the server shares its tools, so change a copy
		c.Name = "v1_" + t.Name
		out[i] = &c
	}
	return out, nil
}

func (versioned) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	inner, ok := strings.CutPrefix(name, "v1_")
	if !ok {
		return fastmcp.Tool{}, false
	}
	tool, found := next(ctx, inner)
	if found && tool.Definition != nil {
		c := *tool.Definition
		c.Name = name
		tool.Definition = &c
	}
	return tool, found
}

func greeterServer() *fastmcp.Server {
	s := fastmcp.New("greeter")
	fastmcp.AddTool(s, "greet", func(_ context.Context, in struct {
		Name string `json:"name"`
	},
	) (string, error) {
		return "Hello, " + in.Name + "!", nil
	})
	return s
}

// showToolsAndCall lists the tools of s and calls one with args.
func showToolsAndCall(s *fastmcp.Server, call string, args any) {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	tools, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	for _, t := range tools {
		fmt.Println(t.Name)
	}
	res, err := c.CallTool(ctx, call, args)
	if err != nil {
		panic(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
}

func ExampleTransform() {
	s := greeterServer()
	s.AddTransform(versioned{})

	showToolsAndCall(s, "v1_greet", map[string]string{"name": "Ada"})
	// Output:
	// v1_greet
	// Hello, Ada!
}

func ExampleServer_AddTransform() {
	s := greeterServer()
	// Transforms stack: the second sees the names the first gives.
	s.AddTransform(versioned{})
	s.AddTransform(versioned{})

	showToolsAndCall(s, "v1_v1_greet", map[string]string{"name": "Ada"})
	// Output:
	// v1_v1_greet
	// Hello, Ada!
}

func ExampleWithTransforms() {
	gateway := fastmcp.New("gateway")
	// The transform sees the mounted server's names; the namespace applies
	// after it.
	gateway.Mount(greeterServer(), fastmcp.WithTransforms(versioned{}), fastmcp.WithNamespace("hello"))

	showToolsAndCall(gateway, "hello_v1_greet", map[string]string{"name": "Ada"})
	// Output:
	// hello_v1_greet
	// Hello, Ada!
}

// shouting serves one tool of its own, shout, beside the tools below it.
type shouting struct {
	fastmcp.BaseTransform
	shout fastmcp.Tool
}

func newShouting() shouting {
	return shouting{shout: fastmcp.NewTool("shout", func(_ context.Context, in struct {
		Text string `json:"text"`
	},
	) (string, error) {
		return strings.ToUpper(in.Text), nil
	}, fastmcp.Description("Repeat the text in capitals."))}
}

func (s shouting) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	return append(tools, s.shout.Definition), nil
}

func (s shouting) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if name == s.shout.Definition.Name {
		return s.shout, true
	}
	return next(ctx, name)
}

func ExampleNewTool() {
	s := greeterServer()
	s.AddTransform(newShouting())

	showToolsAndCall(s, "shout", map[string]string{"text": "hello"})
	// Output:
	// greet
	// shout
	// HELLO
}

func ExampleTool() {
	tool := fastmcp.NewTool("shout", func(_ context.Context, in struct {
		Text string `json:"text"`
	},
	) (string, error) {
		return strings.ToUpper(in.Text), nil
	})
	fmt.Println(tool.Definition.Name)
	fmt.Println(tool.Call != nil)
	// Output:
	// shout
	// true
}

// loggedTools logs each tool a call reaches.
type loggedTools struct{ fastmcp.BaseTransform }

func (loggedTools) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	tool, ok := next(ctx, name)
	fmt.Println("found", name, ok)
	return tool, ok
}

func ExampleGetToolFunc() {
	s := greeterServer()
	s.AddTransform(loggedTools{})

	showToolsAndCall(s, "greet", map[string]string{"name": "Ada"})
	// Output:
	// greet
	// found greet true
	// Hello, Ada!
}

// aliasedDocs serves the resource docs://readme at readme:// too.
type aliasedDocs struct{ fastmcp.BaseTransform }

func (aliasedDocs) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.ReadResourceFunc) (*mcp.ReadResourceResult, bool, error) {
	if req.Params.URI != "readme://" {
		return next(ctx, req)
	}
	params := *req.Params
	params.URI = "docs://readme"
	aliased := *req
	aliased.Params = &params
	return next(ctx, &aliased)
}

func ExampleReadResourceFunc() {
	s := fastmcp.New("docs")
	fastmcp.AddResource(s, "docs://readme", func(context.Context) (string, error) { return "Read me.", nil })
	s.AddTransform(aliasedDocs{})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	res, err := c.ReadResource(ctx, "readme://")
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Contents[0].Text)
	// Output:
	// Read me.
}

// politePrompts adds a closing line to every prompt.
type politePrompts struct{ fastmcp.BaseTransform }

func (politePrompts) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	res, ok, err := next(ctx, req)
	if !ok || err != nil {
		return res, ok, err
	}
	c := *res
	c.Messages = append(c.Messages, &mcp.PromptMessage{Role: "user", Content: &mcp.TextContent{Text: "Thank you."}})
	return &c, true, nil
}

func ExampleGetPromptFunc() {
	s := fastmcp.New("prompts")
	fastmcp.AddPrompt(s, "ask", func(context.Context, struct{}) (string, error) { return "What time is it?", nil })
	s.AddTransform(politePrompts{})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	res, err := c.GetPrompt(ctx, "ask", nil)
	if err != nil {
		panic(err)
	}
	for _, m := range res.Messages {
		text, _ := m.Content.(*mcp.TextContent)
		fmt.Println(text.Text)
	}
	// Output:
	// What time is it?
	// Thank you.
}

func ExampleCallTool() {
	s := greeterServer()
	fastmcp.AddTool(s, "greet_twice", func(ctx context.Context, in struct {
		Name string `json:"name"`
	},
	) (string, error) {
		res, err := fastmcp.CallTool(ctx, "greet", map[string]string{"name": in.Name})
		if err != nil {
			return "", err
		}
		text, _ := res.Content[0].(*mcp.TextContent)
		return text.Text + " " + text.Text, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	res, err := c.CallTool(ctx, "greet_twice", map[string]string{"name": "Ada"})
	if err != nil {
		panic(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	// Output:
	// Hello, Ada! Hello, Ada!
}

func ExampleCalledInProcess() {
	s := fastmcp.New("caller")
	fastmcp.AddTool(s, "who", func(ctx context.Context, _ struct{}) (string, error) {
		if fastmcp.CalledInProcess(ctx) {
			return "called by a handler", nil
		}
		return "called by the client", nil
	})
	fastmcp.AddTool(s, "relay", func(ctx context.Context, _ struct{}) (string, error) {
		res, err := fastmcp.CallTool(ctx, "who", nil)
		if err != nil {
			return "", err
		}
		text, _ := res.Content[0].(*mcp.TextContent)
		return text.Text, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	for _, tool := range []string{"who", "relay"} {
		got, err := client.CallToolAs[string](ctx, c, tool, nil)
		if err != nil {
			panic(err)
		}
		fmt.Println(got)
	}
	// Output:
	// called by the client
	// called by a handler
}

// unchanged exercises every BaseTransform method directly.
var unchanged fastmcp.BaseTransform

func ExampleBaseTransform() {
	// A transform that embeds BaseTransform and overrides nothing changes
	// nothing.
	s := greeterServer()
	s.AddTransform(unchanged)

	showToolsAndCall(s, "greet", map[string]string{"name": "Ada"})
	// Output:
	// greet
	// Hello, Ada!
}

func ExampleBaseTransform_ListTools() {
	tools, _ := unchanged.ListTools(context.Background(), []*mcp.Tool{{Name: "greet"}})
	fmt.Println(tools[0].Name)
	// Output: greet
}

func ExampleBaseTransform_GetTool() {
	next := func(context.Context, string) (fastmcp.Tool, bool) {
		return fastmcp.Tool{Definition: &mcp.Tool{Name: "greet"}}, true
	}
	tool, ok := unchanged.GetTool(context.Background(), "greet", next)
	fmt.Println(tool.Definition.Name, ok)
	// Output: greet true
}

func ExampleBaseTransform_ListResources() {
	resources, _ := unchanged.ListResources(context.Background(), []*mcp.Resource{{URI: "docs://readme"}})
	fmt.Println(resources[0].URI)
	// Output: docs://readme
}

func ExampleBaseTransform_ListResourceTemplates() {
	templates, _ := unchanged.ListResourceTemplates(context.Background(), []*mcp.ResourceTemplate{{URITemplate: "docs://{page}"}})
	fmt.Println(templates[0].URITemplate)
	// Output: docs://{page}
}

func ExampleBaseTransform_ReadResource() {
	next := func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{Text: "Read me."}}}, true, nil
	}
	req := &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "docs://readme"}}
	res, ok, _ := unchanged.ReadResource(context.Background(), req, next)
	fmt.Println(res.Contents[0].Text, ok)
	// Output: Read me. true
}

func ExampleBaseTransform_ListPrompts() {
	prompts, _ := unchanged.ListPrompts(context.Background(), []*mcp.Prompt{{Name: "ask"}})
	fmt.Println(prompts[0].Name)
	// Output: ask
}

func ExampleBaseTransform_GetPrompt() {
	next := func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
		return &mcp.GetPromptResult{Description: "Ask the time."}, true, nil
	}
	req := &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "ask"}}
	res, ok, _ := unchanged.GetPrompt(context.Background(), req, next)
	fmt.Println(res.Description, ok)
	// Output: Ask the time. true
}

func ExampleServer_ToolNameBeforeTransforms() {
	s := greeterServer()
	s.AddTransform(versioned{})
	// An extension keyed by tool name finds the setting it has for greet
	// when the client calls v1_greet.
	fastmcp.AddTool(s, "which", func(ctx context.Context, in struct {
		Name string `json:"name"`
	},
	) (string, error) {
		below, ok := s.ToolNameBeforeTransforms(ctx, in.Name)
		return fmt.Sprint(below, " ", ok), nil
	})

	showToolsAndCall(s, "v1_which", map[string]string{"name": "v1_greet"})
	// Output:
	// v1_greet
	// v1_which
	// greet true
}
