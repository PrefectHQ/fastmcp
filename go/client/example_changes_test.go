package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
)

// newChangingServer returns an SDK server that tells clients when its
// tools, prompts, or resources change, and lets them subscribe to
// resources.
func newChangingServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "changing", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{ListChanged: true},
			Prompts:   &mcp.PromptCapabilities{ListChanged: true},
			Resources: &mcp.ResourceCapabilities{ListChanged: true, Subscribe: true},
		},
		SubscribeHandler:   func(context.Context, *mcp.SubscribeRequest) error { return nil },
		UnsubscribeHandler: func(context.Context, *mcp.UnsubscribeRequest) error { return nil },
	})
}

// ackWatcher is an extension that reports each subscription the server
// acknowledges. A client opens its subscriptions in the background, and the
// server notifies only the ones it has registered, so a program that must
// not miss a change waits for the acknowledgement first.
type ackWatcher struct{ acked chan struct{} }

func (ackWatcher) Identifier() string { return "example/ack-watcher" }

func (ackWatcher) Settings() map[string]any { return nil }

func (w ackWatcher) Register(c *mcp.Client) {
	c.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "notifications/subscriptions/acknowledged" {
				select {
				case w.acked <- struct{}{}:
				default:
				}
			}
			return next(ctx, method, req)
		}
	})
}

// connectChanging connects a client to a new changing server. The returned
// channel receives once for each subscription the server acknowledges.
func connectChanging(opts ...client.Option) (*mcp.Server, *client.Client, <-chan struct{}) {
	return connectServer(newChangingServer(), opts...)
}

// connectServer connects a client to s, as connectChanging does.
func connectServer(s *mcp.Server, opts ...client.Option) (*mcp.Server, *client.Client, <-chan struct{}) {
	acks := ackWatcher{acked: make(chan struct{}, 4)}
	opts = append(opts, client.WithExtension(acks))
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := s.Connect(context.Background(), serverEnd, nil); err != nil {
		log.Fatal(err)
	}
	c, err := client.Connect(context.Background(), clientEnd, opts...)
	if err != nil {
		log.Fatal(err)
	}
	return s, c, acks.acked
}

func ExampleWithToolListChanged() {
	changed := make(chan struct{})
	s, c, subscribed := connectChanging(client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {
		changed <- struct{}{}
	}))

	<-subscribed
	s.AddTool(&mcp.Tool{Name: "late", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	<-changed

	tools, err := c.ListTools(context.Background())
	fmt.Println(len(tools), err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 <nil>
}

func ExampleWithPromptListChanged() {
	changed := make(chan struct{})
	s, c, subscribed := connectChanging(client.WithPromptListChanged(func(context.Context, *mcp.PromptListChangedRequest) {
		changed <- struct{}{}
	}))

	<-subscribed
	s.AddPrompt(&mcp.Prompt{Name: "late"}, greet)
	<-changed

	prompts, err := c.ListPrompts(context.Background())
	fmt.Println(len(prompts), err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 <nil>
}

func ExampleWithResourceListChanged() {
	changed := make(chan struct{})
	s, c, subscribed := connectChanging(client.WithResourceListChanged(func(context.Context, *mcp.ResourceListChangedRequest) {
		changed <- struct{}{}
	}))

	<-subscribed
	s.AddResource(&mcp.Resource{Name: "late", URI: "test://late"}, readText)
	<-changed

	resources, err := c.ListResources(context.Background())
	fmt.Println(len(resources), err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 <nil>
}

func ExampleWithResourceUpdated() {
	updated := make(chan string)
	s, c, subscribed := connectChanging(
		client.WithResourceUpdated(func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			updated <- req.Params.URI
		}))

	if err := c.Subscribe(context.Background(), "test://clock"); err != nil {
		log.Fatal(err)
	}
	<-subscribed
	if err := s.ResourceUpdated(context.Background(), &mcp.ResourceUpdatedNotificationParams{URI: "test://clock"}); err != nil {
		log.Fatal(err)
	}

	fmt.Println("updated:", <-updated)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: updated: test://clock
}

func ExampleClient_Subscribe() {
	updated := make(chan string)
	s, c, subscribed := connectChanging(
		client.WithResourceUpdated(func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			updated <- req.Params.URI
		}))

	// Subscribe returns at once; the server confirms in the background.
	if err := c.Subscribe(context.Background(), "test://clock"); err != nil {
		log.Fatal(err)
	}
	<-subscribed
	if err := s.ResourceUpdated(context.Background(), &mcp.ResourceUpdatedNotificationParams{URI: "test://clock"}); err != nil {
		log.Fatal(err)
	}

	fmt.Println("updated:", <-updated)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: updated: test://clock
}

func ExampleClient_Unsubscribe() {
	_, c, _ := connectChanging()
	ctx := context.Background()
	if err := c.Subscribe(ctx, "test://clock"); err != nil {
		log.Fatal(err)
	}

	fmt.Println(c.Unsubscribe(ctx, "test://clock"))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: <nil>
}

func ExampleClient_Complete() {
	s := mcp.NewServer(&mcp.Implementation{Name: "completer", Version: "1"}, &mcp.ServerOptions{
		CompletionHandler: func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
			return &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{
				Values: []string{"golang", "gopher"},
			}}, nil
		},
	})
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := s.Connect(context.Background(), serverEnd, nil); err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	c, err := client.Connect(ctx, clientEnd)
	if err != nil {
		log.Fatal(err)
	}

	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "review"}
	res, err := c.Complete(ctx, ref, "topic", "go", nil)
	fmt.Println(res.Completion.Values, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: [golang gopher] <nil>
}

func ExampleErrSubscribeUnsupported() {
	ctx := context.Background()
	c, err := client.Connect(ctx, withoutSubscriptions())
	if err != nil {
		log.Fatal(err)
	}
	err = c.Subscribe(ctx, "test://clock")
	fmt.Println(errors.Is(err, client.ErrSubscribeUnsupported))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}

func ExampleWithListenEnded() {
	ended := make(chan error, 1)
	// restarting(false) refuses the client's first list-changed stream, as
	// a server that restarts does.
	_, c, _ := connectServer(restarting(false),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {}),
		client.WithListenEnded(func(_ context.Context, _ *mcp.SubscriptionsListenParams, err error) {
			ended <- err
		}))

	fmt.Println(<-ended)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: calling "subscriptions/listen": restarting
}

func ExampleClient_ReopenListChanged() {
	ended, changed := make(chan struct{}, 1), make(chan struct{})
	s, c, subscribed := connectServer(restarting(false),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {
			changed <- struct{}{}
		}),
		client.WithListenEnded(func(context.Context, *mcp.SubscriptionsListenParams, error) {
			ended <- struct{}{}
		}))

	<-ended
	if err := c.ReopenListChanged(); err != nil {
		log.Fatal(err)
	}
	<-subscribed
	s.AddTool(&mcp.Tool{Name: "late", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	<-changed
	fmt.Println("the tools changed")
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: the tools changed
}

func ExampleErrNoListChangedStream() {
	// Without a list-changed handler, the client opens no stream.
	_, c, _ := connectChanging()

	err := c.ReopenListChanged()
	fmt.Println(errors.Is(err, client.ErrNoListChangedStream))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}
