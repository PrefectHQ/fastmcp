package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// listenFor connects a client that listens for tool list changes, and
// returns it with a channel that receives once per notification. It waits
// for the server to acknowledge the listen, because a notification sent
// earlier would reach nobody.
func listenFor(s *fastmcp.Server) (*client.Client, <-chan struct{}) {
	acked := listenAcks(s)
	changed := make(chan struct{}, 4)
	c, err := client.Connect(context.Background(), s.InMemory(),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) { changed <- struct{}{} }))
	if err != nil {
		log.Fatal(err)
	}
	<-acked
	return c, changed
}

func exampleEcho(_ context.Context, in struct {
	Text string `json:"text"`
},
) (string, error) {
	return in.Text, nil
}

func ExampleServer_RemoveTool() {
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "echo", exampleEcho)
	c, changed := listenFor(s)

	fmt.Println(s.RemoveTool("echo"))
	<-changed
	tools, err := c.ListTools(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(tools), s.RemoveTool("echo"))
	_ = c.Close()
	// Output:
	// true
	// 0 false
}

func ExampleServer_RemovePrompt() {
	s := fastmcp.New("prompts")
	fastmcp.AddPrompt(s, "greet", plainPrompt)

	fmt.Println(s.RemovePrompt("greet"), s.RemovePrompt("greet"))
	// Output: true false
}

func ExampleServer_RemoveResource() {
	s := fastmcp.New("resources")
	fastmcp.AddResource(s, "notes://today", plainResource)

	fmt.Println(s.RemoveResource("notes://today"), s.RemoveResource("notes://today"))
	// Output: true false
}

func ExampleServer_RemoveResourceTemplate() {
	s := fastmcp.New("resources")
	fastmcp.AddResourceTemplate(s, "notes://{day}", func(context.Context, struct {
		Day string `json:"day"`
	},
	) (string, error) {
		return "", nil
	})

	fmt.Println(s.RemoveResourceTemplate("notes://{day}"), s.RemoveResourceTemplate("notes://{day}"))
	// Output: true false
}

func ExampleServer_NotifyToolsChanged() {
	s := fastmcp.New("tools")
	c, changed := listenFor(s)

	// Tell clients to list again after something outside the server, such
	// as a provider's upstream, changed what it serves.
	s.NotifyToolsChanged()
	<-changed
	fmt.Println("tools changed")
	_ = c.Close()
	// Output: tools changed
}

func ExampleServer_NotifyPromptsChanged() {
	s := fastmcp.New("prompts")
	acked := listenAcks(s)
	changed := make(chan struct{}, 4)
	c, err := client.Connect(context.Background(), s.InMemory(),
		client.WithPromptListChanged(func(context.Context, *mcp.PromptListChangedRequest) { changed <- struct{}{} }))
	if err != nil {
		log.Fatal(err)
	}
	<-acked

	s.NotifyPromptsChanged()
	<-changed
	fmt.Println("prompts changed")
	_ = c.Close()
	// Output: prompts changed
}

func ExampleServer_NotifyResourcesChanged() {
	s := fastmcp.New("resources")
	acked := listenAcks(s)
	changed := make(chan struct{}, 4)
	c, err := client.Connect(context.Background(), s.InMemory(),
		client.WithResourceListChanged(func(context.Context, *mcp.ResourceListChangedRequest) { changed <- struct{}{} }))
	if err != nil {
		log.Fatal(err)
	}
	<-acked

	s.NotifyResourcesChanged()
	<-changed
	fmt.Println("resources changed")
	_ = c.Close()
	// Output: resources changed
}

func ExampleServer_NotifyResourceUpdated() {
	s := fastmcp.New("resources")
	fastmcp.AddResource(s, "notes://today", plainResource)
	acked := listenAcks(s)
	updated := make(chan string, 4)
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(),
		client.WithResourceUpdated(func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			updated <- req.Params.URI
		}))
	if err != nil {
		log.Fatal(err)
	}
	if err := c.Subscribe(ctx, "notes://today"); err != nil {
		log.Fatal(err)
	}
	<-acked

	if err := s.NotifyResourceUpdated(ctx, "notes://today"); err != nil {
		log.Fatal(err)
	}
	fmt.Println(<-updated)
	_ = c.Close()
	// Output: notes://today
}
