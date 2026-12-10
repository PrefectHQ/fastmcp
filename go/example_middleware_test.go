package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// requestLogger prints each request before and after the server handles
// it. It skips server/discover, which every client sends on connecting.
type requestLogger struct {
	fastmcp.BaseMiddleware
}

func (requestLogger) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "server/discover" {
		return next(ctx, method, req)
	}
	fmt.Println("->", method)
	res, err := next(ctx, method, req)
	fmt.Println("<-", method, err)
	return res, err
}

func ExampleMiddleware() {
	s := fastmcp.New("logged", fastmcp.WithMiddleware(requestLogger{}))
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "ping", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	// Output:
	// -> tools/call
	// <- tools/call <nil>
}

// named prints its name when a tool call reaches it and when the result
// comes back.
type named struct {
	fastmcp.BaseMiddleware
	name string
}

func (m named) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	fmt.Println(m.name, "in")
	res, err := next(ctx, req)
	fmt.Println(m.name, "out")
	return res, err
}

func ExampleWithMiddleware() {
	s := fastmcp.New("layered", fastmcp.WithMiddleware(named{name: "first"}, named{name: "second"}))
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) {
		fmt.Println("tool")
		return "pong", nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "ping", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	// Output:
	// first in
	// second in
	// tool
	// second out
	// first out
}

// maintenance answers every tool call itself, without running the tool.
type maintenance struct {
	fastmcp.BaseMiddleware
}

func (maintenance) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("down for maintenance")}}, nil
}

func ExampleServer_AddMiddleware() {
	s := fastmcp.New("service")
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	s.AddMiddleware(maintenance{})
	res, err := c.CallTool(ctx, "ping", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output: down for maintenance
}

// hideInternal hides tools tagged "internal" from tools/list.
type hideInternal struct {
	fastmcp.BaseMiddleware
}

func (hideInternal) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Tools = slices.DeleteFunc(res.Tools, func(t *mcp.Tool) bool {
		fastmcpMeta, _ := t.Meta["fastmcp"].(map[string]any)
		tags, _ := fastmcpMeta["tags"].([]string)
		return slices.Contains(tags, "internal")
	})
	return res, nil
}

func ExampleBaseMiddleware() {
	s := fastmcp.New("tools", fastmcp.WithMiddleware(hideInternal{}))
	fastmcp.AddTool(s, "search", func(context.Context, struct{}) (string, error) { return "", nil })
	fastmcp.AddTool(s, "reindex", func(context.Context, struct{}) (string, error) { return "", nil },
		fastmcp.Tags("internal"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, t := range tools {
		fmt.Println(t.Name)
	}
	_ = c.Close()
	// Output: search
}

// refuseAdmin refuses calls to tools tagged "admin". An *fastmcp.Error
// from OnCallTool reaches the client as a tool error.
type refuseAdmin struct {
	fastmcp.BaseMiddleware
}

func (refuseAdmin) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	tool, ok := fastmcp.LookupTool(ctx, req.Params.Name)
	if ok {
		fastmcpMeta, _ := tool.Meta["fastmcp"].(map[string]any)
		if tags, _ := fastmcpMeta["tags"].([]string); slices.Contains(tags, "admin") {
			return nil, fastmcp.Errorf("%s is for administrators", req.Params.Name)
		}
	}
	return next(ctx, req)
}

func ExampleLookupTool() {
	s := fastmcp.New("tools", fastmcp.WithMiddleware(refuseAdmin{}))
	fastmcp.AddTool(s, "drop_tables", func(context.Context, struct{}) (string, error) { return "dropped", nil },
		fastmcp.Tags("admin"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallToolRaw(ctx, "drop_tables", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(res.IsError, text.Text)
	_ = c.Close()
	// Output: true drop_tables is for administrators
}

// errUnavailable is the error the inventory tool fails with while its
// backend restarts.
var errUnavailable = errors.New("inventory backend unavailable")

// retryUnavailable calls a tool a second time when it failed with
// errUnavailable. It sees the tool's own error, before the server masks it.
type retryUnavailable struct {
	fastmcp.BaseMiddleware
}

func (retryUnavailable) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	if errors.Is(err, errUnavailable) {
		return next(ctx, req)
	}
	return res, err
}

func ExampleMiddleware_retry() {
	s := fastmcp.New("inventory", fastmcp.WithMaskErrorDetails(), fastmcp.WithMiddleware(retryUnavailable{}))
	calls := 0
	fastmcp.AddTool(s, "stock", func(context.Context, struct{}) (string, error) {
		calls++
		if calls == 1 {
			return "", fmt.Errorf("stock: %w", errUnavailable)
		}
		return "12 in stock", nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallToolRaw(ctx, "stock", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(res.IsError, text.Text, calls)
	_ = c.Close()
	// Output: false 12 in stock 2
}

// beforeEachRequest runs fn before every request but server/discover.
type beforeEachRequest struct {
	fastmcp.BaseMiddleware
	fn func(ctx context.Context)
}

func (m beforeEachRequest) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method != "server/discover" {
		m.fn(ctx)
	}
	return next(ctx, method, req)
}

// listToolsOnce connects to s, lists its tools once, and disconnects.
func listToolsOnce(s *fastmcp.Server) {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.ListTools(ctx); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
}

func ExampleLookupPrompt() {
	s := fastmcp.New("notes", fastmcp.WithMiddleware(beforeEachRequest{fn: func(ctx context.Context) {
		prompt, ok := fastmcp.LookupPrompt(ctx, "review")
		fmt.Println(ok, prompt.Description)
	}}))
	fastmcp.AddPrompt(s, "review", reviewNotes, fastmcp.Description("Start a review of some notes."))

	listToolsOnce(s)
	// Output: true Start a review of some notes.
}

func ExampleLookupResource() {
	s := fastmcp.New("notes", fastmcp.WithMiddleware(beforeEachRequest{fn: func(ctx context.Context) {
		resource, ok := fastmcp.LookupResource(ctx, "notes://readme")
		fmt.Println(ok, resource.Description)
	}}))
	fastmcp.AddResource(s, "notes://readme", func(context.Context) (string, error) { return "", nil },
		fastmcp.Description("How notes are stored."))

	listToolsOnce(s)
	// Output: true How notes are stored.
}

type noteName struct {
	Name string `json:"name"`
}

func ExampleLookupResourceTemplate() {
	s := fastmcp.New("notes", fastmcp.WithMiddleware(beforeEachRequest{fn: func(ctx context.Context) {
		template, ok := fastmcp.LookupResourceTemplate(ctx, "notes://todo")
		fmt.Println(ok, template.URITemplate)
	}}))
	fastmcp.AddResourceTemplate(s, "notes://{name}", func(_ context.Context, n noteName) (string, error) {
		return n.Name, nil
	})

	listToolsOnce(s)
	// Output: true notes://{name}
}

// greeting adds to the instructions clients see in the discover result.
type greeting struct {
	fastmcp.BaseMiddleware
}

func (greeting) OnDiscover(ctx context.Context, req *fastmcp.DiscoverRequest, next fastmcp.CallNext[*fastmcp.DiscoverRequest, *mcp.DiscoverResult]) (*mcp.DiscoverResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Instructions += " Be kind."
	return res, nil
}

func ExampleDiscoverRequest() {
	s := fastmcp.New("kind", fastmcp.WithInstructions("Use the tools."), fastmcp.WithMiddleware(greeting{}))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Session().InitializeResult().Instructions)
	_ = c.Close()
	// Output: Use the tools. Be kind.
}

func ExampleCallNext() {
	var next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result] = func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("from the tool")}}, nil
	}

	res, _ := named{name: "logger"}.OnCallTool(context.Background(), &mcp.CallToolRequest{}, next)
	result, _ := res.(*mcp.CallToolResult)
	text, _ := result.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	// Output:
	// logger in
	// logger out
	// from the tool
}

// passThrough is a next that prints its method and returns no result.
func passThrough(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
	fmt.Println("next ran for", method)
	return nil, nil
}

func ExampleBaseMiddleware_OnMessage() {
	_, err := fastmcp.BaseMiddleware{}.OnMessage(context.Background(), "tools/list", &mcp.ListToolsRequest{}, passThrough)
	fmt.Println(err)
	// Output:
	// next ran for tools/list
	// <nil>
}

func ExampleBaseMiddleware_OnRequest() {
	_, err := fastmcp.BaseMiddleware{}.OnRequest(context.Background(), "tools/list", &mcp.ListToolsRequest{}, passThrough)
	fmt.Println(err)
	// Output:
	// next ran for tools/list
	// <nil>
}

func ExampleBaseMiddleware_OnNotification() {
	_, err := fastmcp.BaseMiddleware{}.OnNotification(context.Background(), "notifications/progress",
		&mcp.ProgressNotificationServerRequest{}, passThrough)
	fmt.Println(err)
	// Output:
	// next ran for notifications/progress
	// <nil>
}

// nextReturns returns a CallNext that returns res.
func nextReturns[Req, Res any](res Res) fastmcp.CallNext[Req, Res] {
	return func(context.Context, Req) (Res, error) { return res, nil }
}

func ExampleBaseMiddleware_OnDiscover() {
	res, _ := fastmcp.BaseMiddleware{}.OnDiscover(context.Background(), &fastmcp.DiscoverRequest{},
		nextReturns[*fastmcp.DiscoverRequest](&mcp.DiscoverResult{Instructions: "from next"}))
	fmt.Println(res.Instructions)
	// Output: from next
}

func ExampleBaseMiddleware_OnCallTool() {
	res, _ := fastmcp.BaseMiddleware{}.OnCallTool(context.Background(), &mcp.CallToolRequest{},
		nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{IsError: true}))
	result, _ := res.(*mcp.CallToolResult)
	fmt.Println(result.IsError)
	// Output: true
}

func ExampleBaseMiddleware_OnReadResource() {
	res, _ := fastmcp.BaseMiddleware{}.OnReadResource(context.Background(), &mcp.ReadResourceRequest{},
		nextReturns[*mcp.ReadResourceRequest](&mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{Text: "from next"}}}))
	fmt.Println(res.Contents[0].Text)
	// Output: from next
}

func ExampleBaseMiddleware_OnGetPrompt() {
	res, _ := fastmcp.BaseMiddleware{}.OnGetPrompt(context.Background(), &mcp.GetPromptRequest{},
		nextReturns[*mcp.GetPromptRequest](&mcp.GetPromptResult{Description: "from next"}))
	fmt.Println(res.Description)
	// Output: from next
}

func ExampleBaseMiddleware_OnListTools() {
	res, _ := fastmcp.BaseMiddleware{}.OnListTools(context.Background(), &mcp.ListToolsRequest{},
		nextReturns[*mcp.ListToolsRequest](&mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "search"}}}))
	fmt.Println(res.Tools[0].Name)
	// Output: search
}

func ExampleBaseMiddleware_OnListResources() {
	res, _ := fastmcp.BaseMiddleware{}.OnListResources(context.Background(), &mcp.ListResourcesRequest{},
		nextReturns[*mcp.ListResourcesRequest](&mcp.ListResourcesResult{Resources: []*mcp.Resource{{URI: "notes://readme"}}}))
	fmt.Println(res.Resources[0].URI)
	// Output: notes://readme
}

func ExampleBaseMiddleware_OnListResourceTemplates() {
	res, _ := fastmcp.BaseMiddleware{}.OnListResourceTemplates(context.Background(), &mcp.ListResourceTemplatesRequest{},
		nextReturns[*mcp.ListResourceTemplatesRequest](&mcp.ListResourceTemplatesResult{
			ResourceTemplates: []*mcp.ResourceTemplate{{URITemplate: "notes://{name}"}},
		}))
	fmt.Println(res.ResourceTemplates[0].URITemplate)
	// Output: notes://{name}
}

func ExampleBaseMiddleware_OnListPrompts() {
	res, _ := fastmcp.BaseMiddleware{}.OnListPrompts(context.Background(), &mcp.ListPromptsRequest{},
		nextReturns[*mcp.ListPromptsRequest](&mcp.ListPromptsResult{Prompts: []*mcp.Prompt{{Name: "review"}}}))
	fmt.Println(res.Prompts[0].Name)
	// Output: review
}

func ExampleBaseMiddleware_OnComplete() {
	res, _ := fastmcp.BaseMiddleware{}.OnComplete(context.Background(), &mcp.CompleteRequest{},
		nextReturns[*mcp.CompleteRequest](&mcp.CompleteResult{Completion: mcp.CompletionResultDetails{Values: []string{"errors"}}}))
	fmt.Println(res.Completion.Values)
	// Output: [errors]
}

func ExampleBaseMiddleware_CheckResourceAccess() {
	err := fastmcp.BaseMiddleware{}.CheckResourceAccess(context.Background(), &mcp.ReadResourceRequest{})
	fmt.Println(err)
	// Output: <nil>
}
