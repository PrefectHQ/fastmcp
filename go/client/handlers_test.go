package client_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// connectRaw connects to an SDK server in memory, for behavior that
// fastmcp.Server does not offer yet.
func connectRaw(t *testing.T, s *mcp.Server, opts ...client.Option) *client.Client {
	t.Helper()
	c, err := client.Connect(t.Context(), memoryTransport(t, s), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// changing returns a server that advertises list-changed notifications
// and a resource that can be subscribed to.
func changing() *mcp.Server {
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

// arrival receives from events, failing the test when the test's own
// deadline passes first.
func arrival[T any](t *testing.T, events <-chan T) T {
	t.Helper()
	select {
	case v := <-events:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("no notification arrived")
		panic("unreachable")
	}
}

func TestListChangedHandlersAreCalled(t *testing.T) {
	t.Parallel()
	tools, prompts, resources := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	s := changing()
	acks := ackWatcher{acked: make(chan struct{}, 4)}
	connectRaw(t, s, client.WithExtension(acks),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) { tools <- struct{}{} }),
		client.WithPromptListChanged(func(context.Context, *mcp.PromptListChangedRequest) { prompts <- struct{}{} }),
		client.WithResourceListChanged(func(context.Context, *mcp.ResourceListChangedRequest) { resources <- struct{}{} }),
	)

	// The subscription opens in the background, and a server notifies only
	// the subscriptions it has registered.
	arrival(t, acks.acked)
	s.AddTool(&mcp.Tool{Name: "new", InputSchema: object()}, capabilityTool)
	s.AddPrompt(&mcp.Prompt{Name: "new"}, greet)
	s.AddResource(&mcp.Resource{Name: "new", URI: "test://new"}, readText)

	arrival(t, tools)
	arrival(t, prompts)
	arrival(t, resources)
}

func TestResourceUpdatedHandlerIsCalledForSubscriptions(t *testing.T) {
	t.Parallel()
	updated := make(chan string, 1)
	watcher := ackWatcher{acked: make(chan struct{}, 1)}
	s := changing()
	c := connectRaw(t, s, client.WithExtension(watcher),
		client.WithResourceUpdated(func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			updated <- req.Params.URI
		}))
	if err := c.Subscribe(t.Context(), "test://a"); err != nil {
		t.Fatal(err)
	}
	arrival(t, watcher.acked)

	if err := s.ResourceUpdated(t.Context(), &mcp.ResourceUpdatedNotificationParams{URI: "test://a"}); err != nil {
		t.Fatal(err)
	}

	if got := arrival(t, updated); got != "test://a" {
		t.Fatalf("got %q", got)
	}
	if err := c.Unsubscribe(t.Context(), "test://a"); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteReturnsTheServersCompletions(t *testing.T) {
	t.Parallel()
	s := mcp.NewServer(&mcp.Implementation{Name: "completer", Version: "1"}, &mcp.ServerOptions{
		CompletionHandler: func(_ context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
			values := []string{req.Params.Ref.Name + ":" + req.Params.Argument.Name + ":" + req.Params.Argument.Value}
			if req.Params.Context != nil {
				values = append(values, req.Params.Context.Arguments["lang"])
			}
			return &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{Values: values}}, nil
		},
	})
	c := connectRaw(t, s)
	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "review"}

	plain, plainErr := c.Complete(t.Context(), ref, "topic", "go", nil)
	resolved, resolvedErr := c.Complete(t.Context(), ref, "topic", "go", map[string]string{"lang": "en"})

	if plainErr != nil || resolvedErr != nil {
		t.Fatal(plainErr, resolvedErr)
	}
	if got := strings.Join(plain.Completion.Values, ","); got != "review:topic:go" {
		t.Fatalf("plain: %q", got)
	}
	if got := strings.Join(resolved.Completion.Values, ","); got != "review:topic:go,en" {
		t.Fatalf("resolved: %q", got)
	}
}

func TestInstructionsAndCapabilitiesAreTheServers(t *testing.T) {
	t.Parallel()
	c := connect(t, fastmcp.New("guide", fastmcp.WithInstructions("Be kind.")))

	if c.Instructions() != "Be kind." || c.Capabilities() == nil {
		t.Fatalf("instructions %q, capabilities %+v", c.Instructions(), c.Capabilities())
	}
}
