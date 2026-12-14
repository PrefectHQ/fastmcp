// Command custom-tool-serializer returns YAML alongside structured tool data.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v3"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type exampleData struct {
	Name   string `json:"name"`
	Value  int    `json:"value"`
	Status bool   `json:"status"`
}

func withYAML(data any) (*fastmcp.ToolResult, error) {
	text, err := yaml.Marshal(data)
	if err != nil {
		return nil, err
	}
	return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text(string(text))}, StructuredContent: data}, nil
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("CustomSerializerExample")
	fastmcp.AddTool(s, "get_example_data", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return withYAML(exampleData{Name: "Test", Value: 123, Status: true})
	})
	fastmcp.AddTool(s, "get_json_data", func(context.Context, struct{}) (map[string]any, error) {
		return map[string]any{"format": "json", "data": []int{1, 2, 3}}, nil
	})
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
