package middleware_test

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
	"github.com/prefectlabs/fastmcp-go/store"
)

// counted returns a CallNext that returns res and counts its runs.
func counted[Req, Res any](res Res, runs *int) fastmcp.CallNext[Req, Res] {
	return func(context.Context, Req) (Res, error) {
		*runs++
		return res, nil
	}
}

func ExampleNewResponseCachingMiddleware() {
	s := fastmcp.New("cached", fastmcp.WithMiddleware(
		middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
			CallTool: middleware.CallToolCacheSettings{
				CacheSettings: middleware.CacheSettings{TTL: 10 * time.Minute},
				ExcludedTools: []string{"clock"},
			},
		}),
	))
	calls := 0
	fastmcp.AddTool(s, "square", func(_ context.Context, in struct {
		N int `json:"n"`
	},
	) (int, error) {
		calls++
		return in.N * in.N, nil
	})
	for range 3 {
		fmt.Println(call(s, "square", map[string]any{"n": 7}))
	}
	fmt.Println("ran", calls, "time")
	// Output:
	// 49
	// 49
	// 49
	// ran 1 time
}

func ExampleResponseCachingMiddleware() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	s := fastmcp.New("cached", fastmcp.WithMiddleware(cache))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })
	call(s, "echo", map[string]any{"text": "hi"})
	call(s, "echo", map[string]any{"text": "hi"})
	stats := cache.Statistics().CallTool
	fmt.Println("hits", stats.Hits, "misses", stats.Misses)
	// Output: hits 1 misses 1
}

func ExampleResponseCachingMiddleware_Statistics() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	next := counted[*mcp.ListToolsRequest](&mcp.ListToolsResult{}, &runs)
	for range 4 {
		_, _ = cache.OnListTools(context.Background(), &mcp.ListToolsRequest{}, next)
	}
	stats := cache.Statistics().ListTools
	fmt.Println("listed", runs, "time; hits", stats.Hits, "misses", stats.Misses, "puts", stats.Puts)
	// Output: listed 1 time; hits 3 misses 1 puts 1
}

func ExampleResponseCachingMiddleware_OnListTools() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	listed := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "echo"}}}
	for range 2 {
		res, _ := cache.OnListTools(context.Background(), &mcp.ListToolsRequest{}, counted[*mcp.ListToolsRequest](listed, &runs))
		fmt.Println(res.Tools[0].Name, runs)
	}
	// Output:
	// echo 1
	// echo 1
}

func ExampleResponseCachingMiddleware_OnListResources() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	listed := &mcp.ListResourcesResult{Resources: []*mcp.Resource{{URI: "data://x", Name: "x"}}}
	for range 2 {
		res, _ := cache.OnListResources(context.Background(), &mcp.ListResourcesRequest{}, counted[*mcp.ListResourcesRequest](listed, &runs))
		fmt.Println(res.Resources[0].URI, runs)
	}
	// Output:
	// data://x 1
	// data://x 1
}

func ExampleResponseCachingMiddleware_OnListPrompts() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	listed := &mcp.ListPromptsResult{Prompts: []*mcp.Prompt{{Name: "greet"}}}
	for range 2 {
		res, _ := cache.OnListPrompts(context.Background(), &mcp.ListPromptsRequest{}, counted[*mcp.ListPromptsRequest](listed, &runs))
		fmt.Println(res.Prompts[0].Name, runs)
	}
	// Output:
	// greet 1
	// greet 1
}

func ExampleResponseCachingMiddleware_OnCallTool() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	next := func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		runs++
		return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("ok")}}, nil
	}
	for range 2 {
		res, _ := cache.OnCallTool(context.Background(), echoRequest(), next)
		fmt.Println(firstText(res), runs)
	}
	// Output:
	// ok 1
	// ok 1
}

func ExampleResponseCachingMiddleware_OnReadResource() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	read := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "data://x", Text: "body"}}}
	req := &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "data://x"}}
	for range 2 {
		res, _ := cache.OnReadResource(context.Background(), req, counted[*mcp.ReadResourceRequest](read, &runs))
		fmt.Println(res.Contents[0].Text, runs)
	}
	// Output:
	// body 1
	// body 1
}

func ExampleResponseCachingMiddleware_OnGetPrompt() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	prompt := &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: fastmcp.Text("hello")}}}
	req := &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "greet"}}
	for range 2 {
		res, _ := cache.OnGetPrompt(context.Background(), req, counted[*mcp.GetPromptRequest](prompt, &runs))
		fmt.Println(res.Messages[0].Role, runs)
	}
	// Output:
	// user 1
	// user 1
}

func ExampleResponseCachingOptions() {
	// Keep entries in a store of your own, give each tenant its own
	// entries, and cap what the cache holds.
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
		Store:       store.NewMemory(),
		MaxEntries:  1000,
		MaxItemSize: 64 << 10,
		Partition: func(ctx context.Context) string {
			return fastmcp.Headers(ctx).Get("X-Tenant")
		},
		Live: func(uri string) bool { return uri == "data://clock" },
	})
	fmt.Println(cache != nil)
	// Output: true
}

func ExampleCacheSettings() {
	// Lists live for a minute, and prompts are not cached.
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
		ListTools: middleware.CacheSettings{TTL: time.Minute},
		GetPrompt: middleware.CacheSettings{Disabled: true},
	})
	runs := 0
	req := &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "greet"}}
	for range 2 {
		_, _ = cache.OnGetPrompt(context.Background(), req, counted[*mcp.GetPromptRequest](&mcp.GetPromptResult{}, &runs))
	}
	fmt.Println("rendered", runs, "times")
	// Output: rendered 2 times
}

func ExampleCallToolCacheSettings() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
		CallTool: middleware.CallToolCacheSettings{IncludedTools: []string{"lookup"}},
	})
	runs := 0
	next := func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		runs++
		return &mcp.CallToolResult{}, nil
	}
	for range 2 {
		_, _ = cache.OnCallTool(context.Background(), echoRequest(), next) // echo is not included
	}
	fmt.Println("ran", runs, "times")
	// Output: ran 2 times
}

func ExampleCacheStatistics() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	req := &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "data://x"}}
	read := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "data://x", Text: "body"}}}
	runs := 0
	for range 3 {
		_, _ = cache.OnReadResource(context.Background(), req, counted[*mcp.ReadResourceRequest](read, &runs))
	}
	stats := cache.Statistics().ReadResource
	data, _ := json.Marshal(stats)
	fmt.Println(string(data))
	// Output: {"Hits":2,"Misses":1,"Puts":1}
}

func ExampleResponseCachingStatistics() {
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	stats := cache.Statistics()
	fmt.Println(stats.CallTool.Hits, stats.ListTools.Misses)
	// Output: 0 0
}
