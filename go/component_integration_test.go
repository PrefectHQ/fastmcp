package fastmcp_test

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type itemParams struct {
	ID string `json:"id"`
}

// addEverywhere registers fn as a tool and a prompt called name, a fixed
// resource at name://fixed, and a resource template at name://items/{id},
// so one test can reach the same handler through every kind of component.
func addEverywhere(s *fastmcp.Server, name string, fn func(context.Context) (string, error)) {
	fastmcp.AddTool(s, name, func(ctx context.Context, _ struct{}) (string, error) { return fn(ctx) })
	fastmcp.AddResource(s, name+"://fixed", fn)
	fastmcp.AddResourceTemplate(s, name+"://items/{id}", func(ctx context.Context, _ itemParams) (string, error) {
		return fn(ctx)
	})
	fastmcp.AddPrompt(s, name, func(ctx context.Context, _ struct{}) (string, error) { return fn(ctx) })
}

// integrationServer is the server the cross-transport tests and the child
// process of the command tests serve.
func integrationServer() *fastmcp.Server {
	s := fastmcp.New("integration", withTestStateKey(), quiet())
	addEverywhere(s, "hello", func(context.Context) (string, error) { return "hello", nil })
	addEverywhere(s, "greet", askTwice)
	addEverywhere(s, "report", report)
	return s
}

// readText returns the text of the first contents of a resource read.
func readText(ctx context.Context, c *client.Client, uri string) (string, error) {
	res, err := c.ReadResource(ctx, uri)
	if err != nil {
		return "", err
	}
	return res.Contents[0].Text, nil
}

// renderedPrompt returns the text of the first message of a prompt.
func renderedPrompt(ctx context.Context, c *client.Client, name string) (string, error) {
	res, err := c.GetPrompt(ctx, name, nil)
	if err != nil {
		return "", err
	}
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	return text.Text, nil
}

// componentCalls reaches the handler that addEverywhere registered under
// name through each kind of component, and returns the text it produced.
var componentCalls = []struct {
	kind string
	call func(ctx context.Context, c *client.Client, name string) (string, error)
}{
	{"tool", func(ctx context.Context, c *client.Client, name string) (string, error) {
		return client.CallToolAs[string](ctx, c, name, nil)
	}},
	{"resource", func(ctx context.Context, c *client.Client, name string) (string, error) {
		return readText(ctx, c, name+"://fixed")
	}},
	{"template", func(ctx context.Context, c *client.Client, name string) (string, error) {
		return readText(ctx, c, name+"://items/7")
	}},
	{"prompt", renderedPrompt},
}

func TestEveryComponentAnswersOnEveryTransport(t *testing.T) {
	t.Parallel()
	for _, component := range componentCalls {
		t.Run(component.kind, func(t *testing.T) {
			t.Parallel()
			for _, tr := range fastmcptest.Transports() {
				t.Run(tr.Name, func(t *testing.T) {
					t.Parallel()
					c := tr.Connect(t, integrationServer())

					got, err := component.call(t.Context(), c, "hello")

					if err != nil || got != "hello" {
						t.Fatalf("got %q, %v", got, err)
					}
				})
			}
		})
	}
}
