package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// mustConnect connects a client to s in memory.
func mustConnect(s *fastmcp.Server) *client.Client {
	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	return c
}

func printJSON(v any) {
	out, err := json.Marshal(v)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
}

func noop(context.Context, struct{}) (string, error) { return "ok", nil }

func ExampleWithTitle() {
	s := fastmcp.New("orders", fastmcp.WithTitle("Order desk"))
	c := mustConnect(s)
	fmt.Println(c.ServerInfo().Title)
	_ = c.Close()
	// Output: Order desk
}

func ExampleWithDescription() {
	s := fastmcp.New("orders", fastmcp.WithDescription("Looks up orders."))
	c := mustConnect(s)
	fmt.Println(c.ServerInfo().Description)
	_ = c.Close()
	// Output: Looks up orders.
}

func ExampleWithWebsiteURL() {
	s := fastmcp.New("orders", fastmcp.WithWebsiteURL("https://example.com/orders"))
	c := mustConnect(s)
	fmt.Println(c.ServerInfo().WebsiteURL)
	_ = c.Close()
	// Output: https://example.com/orders
}

func ExampleWithIcons() {
	s := fastmcp.New("orders", fastmcp.WithIcons(mcp.Icon{Source: "https://example.com/orders.png"}))
	c := mustConnect(s)
	fmt.Println(c.ServerInfo().Icons[0].Source)
	_ = c.Close()
	// Output: https://example.com/orders.png
}

func ExampleIcons() {
	s := fastmcp.New("orders")
	fastmcp.AddTool(s, "lookup", noop,
		fastmcp.Icons(mcp.Icon{Source: "https://example.com/lookup.svg", MIMEType: "image/svg+xml", Sizes: []string{"any"}}))
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	printJSON(tools[0].Icons)
	_ = c.Close()
	// Output: [{"src":"https://example.com/lookup.svg","mimeType":"image/svg+xml","sizes":["any"]}]
}

func ExampleMetadataOption() {
	icon := fastmcp.Icons(mcp.Icon{Source: "https://example.com/i.png"})
	s := fastmcp.New("orders")
	fastmcp.AddTool(s, "lookup", noop, icon)
	fastmcp.AddPrompt(s, "triage", noop, icon)
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	prompts, _ := c.ListPrompts(context.Background())
	fmt.Println(tools[0].Icons[0].Source == prompts[0].Icons[0].Source)
	_ = c.Close()
	// Output: true
}

func ExampleResourceAnnotations() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "notes://readme", func(context.Context) (string, error) { return "hi", nil },
		fastmcp.ResourceAnnotations(mcp.Annotations{Audience: []mcp.Role{"user"}, Priority: 1}))
	c := mustConnect(s)
	resources, _ := c.ListResources(context.Background())
	printJSON(resources[0].Annotations)
	_ = c.Close()
	// Output: {"audience":["user"],"priority":1}
}

func ExampleSize() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "notes://readme", func(context.Context) (string, error) { return "hi", nil }, fastmcp.Size(2))
	c := mustConnect(s)
	resources, _ := c.ListResources(context.Background())
	fmt.Println(resources[0].Size)
	_ = c.Close()
	// Output: 2
}

func ExampleCacheHint() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "notes://readme", func(context.Context) (string, error) { return "hi", nil },
		fastmcp.CacheHint(30*time.Second, "private"))
	c := mustConnect(s)
	res, _ := c.ReadResource(context.Background(), "notes://readme")
	fmt.Println(res.TTLMs, res.CacheScope)
	_ = c.Close()
	// Output: 30000 private
}

func ExampleComponentTags() {
	s := fastmcp.New("orders")
	fastmcp.AddTool(s, "lookup", noop, fastmcp.Tags("read", "orders"))
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	// The client decoded the tags from JSON, so they are a []any there,
	// and ComponentTags reads them as it reads the server's own.
	fmt.Println(fastmcp.ComponentTags(tools[0].Meta))
	_ = c.Close()
	// Output: [orders read]
}

func ExampleHasTag() {
	meta := mcp.Meta{"fastmcp": map[string]any{"tags": []string{"read"}}}
	fmt.Println(fastmcp.HasTag(meta, "read"), fastmcp.HasTag(meta, "write"))
	// Output: true false
}

func ExampleAppConfig() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "chart", noop, fastmcp.App(fastmcp.AppConfig{
		ResourceURI: "ui://sales/chart",
		Visibility:  []fastmcp.AppVisibility{fastmcp.VisibleToModel, fastmcp.VisibleToApp},
		Domain:      "sales.example.com",
	}))
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	printJSON(tools[0].Meta["ui"])
	_ = c.Close()
	// Output: {"domain":"sales.example.com","resourceUri":"ui://sales/chart","visibility":["model","app"]}
}

func ExampleApp() {
	s := fastmcp.New("sales")
	border := true
	fastmcp.AddResource(s, "ui://sales/chart", func(context.Context) (string, error) { return "<canvas></canvas>", nil },
		fastmcp.App(fastmcp.AppConfig{
			CSP:           &fastmcp.AppCSP{ConnectDomains: []string{"https://api.example.com"}},
			Permissions:   &fastmcp.AppPermissions{Geolocation: true},
			PrefersBorder: &border,
		}))
	c := mustConnect(s)
	resources, _ := c.ListResources(context.Background())
	printJSON(resources[0].Meta["ui"])
	_ = c.Close()
	// Output: {"csp":{"connectDomains":["https://api.example.com"]},"permissions":{"geolocation":{}},"prefersBorder":true}
}

func ExampleAppOption() {
	option := fastmcp.App(fastmcp.AppConfig{Domain: "sales.example.com"})
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "chart", noop, option)
	fastmcp.AddResource(s, "ui://sales/chart", func(context.Context) (string, error) { return "", nil }, option)
	fmt.Println("registered")
	// Output: registered
}

func ExampleAppVisibility() {
	for _, v := range []fastmcp.AppVisibility{fastmcp.VisibleToModel, fastmcp.VisibleToApp} {
		fmt.Println(v)
	}
	// Output:
	// model
	// app
}

func ExampleVisibleToModel() {
	meta := mcp.Meta{"ui": map[string]any{"visibility": []fastmcp.AppVisibility{fastmcp.VisibleToModel}}}
	fmt.Println(fastmcp.ModelVisible(meta))
	// Output: true
}

func ExampleVisibleToApp() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "refresh", noop, fastmcp.App(fastmcp.AppConfig{Visibility: []fastmcp.AppVisibility{fastmcp.VisibleToApp}}))
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	fmt.Println(tools[0].Meta["ui"])
	_ = c.Close()
	// Output: map[visibility:[app]]
}

func ExampleModelVisible() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "refresh", noop, fastmcp.App(fastmcp.AppConfig{Visibility: []fastmcp.AppVisibility{fastmcp.VisibleToApp}}))
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	fmt.Println(fastmcp.ModelVisible(tools[0].Meta))
	_ = c.Close()
	// Output: false
}

func ExampleAppCSP() {
	csp := fastmcp.AppCSP{ConnectDomains: []string{"https://api.example.com"}, ResourceDomains: []string{"https://cdn.example.com"}}
	printJSON(csp)
	// Output: {"connectDomains":["https://api.example.com"],"resourceDomains":["https://cdn.example.com"]}
}

func ExampleAppCSP_MarshalJSON() {
	csp := fastmcp.AppCSP{Extra: map[string]any{"mediaDomains": []string{"https://media.example.com"}}}
	printJSON(csp)
	// Output: {"mediaDomains":["https://media.example.com"]}
}

func ExampleAppPermissions() {
	printJSON(fastmcp.AppPermissions{Camera: true, Microphone: true})
	// Output: {"camera":{},"microphone":{}}
}

func ExampleAppPermissions_MarshalJSON() {
	printJSON(fastmcp.AppPermissions{ClipboardWrite: true, Extra: map[string]any{"usb": map[string]any{}}})
	// Output: {"clipboardWrite":{},"usb":{}}
}

func ExampleAppConfig_MarshalJSON() {
	printJSON(fastmcp.AppConfig{Domain: "sales.example.com", Extra: map[string]any{"futureField": true}})
	// Output: {"domain":"sales.example.com","futureField":true}
}

func ExampleServer_CheckAppLinks() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "chart", noop, fastmcp.UI("ui://sales/chart"))
	fmt.Println(s.CheckAppLinks())
	// Output: fastmcp: tool "chart" links to "ui://sales/chart", which no resource serves
}

func ExampleAddFileResource() {
	dir, _ := os.MkdirTemp("", "notes")
	defer func() { _ = os.RemoveAll(dir) }()
	_ = os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("Notes live here."), 0o600)

	s := fastmcp.New("notes")
	fastmcp.AddFileResource(s, "notes://readme", filepath.Join(dir, "readme.txt"))
	c := mustConnect(s)
	res, _ := c.ReadResource(context.Background(), "notes://readme")
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output: Notes live here.
}

func ExampleAddDirectoryResource() {
	dir, _ := os.MkdirTemp("", "notes")
	defer func() { _ = os.RemoveAll(dir) }()
	_ = os.WriteFile(filepath.Join(dir, "a.md"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), nil, 0o600)

	s := fastmcp.New("notes")
	fastmcp.AddDirectoryResource(s, "notes://files", dir, fastmcp.DirectoryListing{Pattern: "*.md"})
	c := mustConnect(s)
	res, _ := c.ReadResource(context.Background(), "notes://files")
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output:
	// {
	//   "files": [
	//     "a.md"
	//   ]
	// }
}

func ExampleDirectoryListing() {
	listing := fastmcp.DirectoryListing{Recursive: true, Pattern: "*.md"}
	fmt.Println(listing.Recursive, listing.Pattern)
	// Output: true *.md
}

func ExampleFeedbackReport() {
	s := fastmcp.New("orders")
	fastmcp.AddFeedbackTool(s, func(_ context.Context, r fastmcp.FeedbackReport) error {
		fmt.Println(r.Task+":", r.Suggestion)
		return nil
	})
	c := mustConnect(s)
	_, _ = c.CallTool(context.Background(), "submit_feedback", map[string]any{
		"task": "Find an order", "description": "Paged through every order", "suggestion": "Add search",
	})
	_ = c.Close()
	// Output: Find an order: Add search
}

func ExampleAddFeedbackTool() {
	s := fastmcp.New("orders")
	fastmcp.AddFeedbackTool(s, func(context.Context, fastmcp.FeedbackReport) error { return nil })
	c := mustConnect(s)
	res, _ := c.CallTool(context.Background(), "submit_feedback", map[string]any{"task": "t", "description": "d"})
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output: Feedback received.
}

func ExampleTimeout() {
	s := fastmcp.New("reports")
	fastmcp.AddTool(s, "slow_report", func(ctx context.Context, _ struct{}) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, fastmcp.Timeout(20*time.Millisecond))
	c := mustConnect(s)
	res, _ := c.CallToolRaw(context.Background(), "slow_report", nil)
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(res.IsError, text.Text)
	_ = c.Close()
	// Output: true Tool 'slow_report' execution timed out after 0.02s
}

func ExampleErrToolTimeout() {
	timedOut := make(chan bool, 1)
	s := fastmcp.New("reports")
	s.AddMiddleware(timeoutWatcher{timedOut: timedOut})
	fastmcp.AddTool(s, "slow_report", func(ctx context.Context, _ struct{}) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, fastmcp.Timeout(20*time.Millisecond))
	c := mustConnect(s)
	_, _ = c.CallToolRaw(context.Background(), "slow_report", nil)
	fmt.Println(<-timedOut)
	_ = c.Close()
	// Output: true
}

// timeoutWatcher reports whether a tool call failed with ErrToolTimeout.
type timeoutWatcher struct {
	fastmcp.BaseMiddleware
	timedOut chan<- bool
}

func (w timeoutWatcher) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	w.timedOut <- errors.Is(err, fastmcp.ErrToolTimeout)
	return res, err
}
