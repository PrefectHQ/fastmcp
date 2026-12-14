// Command testing-demo demonstrates how to test MCP components in process.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type (
	numbers struct {
		A int `json:"a"`
		B int `json:"b"`
	}
	factors struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	greetArgs struct {
		Name     string `json:"name"`
		Greeting string `json:"greeting,omitempty" default:"Hello"`
	}
	nameArgs struct {
		Name string `json:"name"`
	}
	helloArgs struct {
		Name string `json:"name,omitempty" default:"World"`
	}
	explainArgs struct {
		Topic       string `json:"topic"`
		DetailLevel string `json:"detail_level,omitempty" default:"medium"`
	}
)

func explain(_ context.Context, in explainArgs) (string, error) {
	switch in.DetailLevel {
	case "simple":
		return "Explain " + in.Topic + " in simple terms for beginners.", nil
	case "detailed":
		return "Provide a detailed, technical explanation of " + in.Topic + ".", nil
	default:
		return "Explain " + in.Topic + " with moderate technical detail.", nil
	}
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Testing Demo")
	fastmcp.AddTool(s, "add", func(_ context.Context, in numbers) (int, error) { return in.A + in.B, nil })
	fastmcp.AddTool(s, "async_multiply", func(_ context.Context, in factors) (float64, error) { return in.X * in.Y, nil })
	fastmcp.AddTool(s, "greet", func(_ context.Context, in greetArgs) (string, error) { return in.Greeting + ", " + in.Name + "!", nil })
	fastmcp.AddResource(s, "demo://info", func(context.Context) (string, error) { return "This is the FastMCP Testing Demo server", nil })
	fastmcp.AddResourceTemplate(s, "demo://greeting/{name}", func(_ context.Context, in nameArgs) (string, error) {
		return "Welcome to FastMCP, " + in.Name + "!", nil
	})
	fastmcp.AddPrompt(s, "hello", func(_ context.Context, in helloArgs) (string, error) {
		return "Say hello to " + in.Name + " in a friendly way.", nil
	})
	fastmcp.AddPrompt(s, "explain", explain)
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
