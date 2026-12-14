// Command dynamic-provider reloads an arithmetic tool catalog from a local fixture.
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type operation struct {
	Name        string
	Description string
}

// Two snapshots stand in for successive reads from a database.
var initial = []operation{
	{"add_numbers", "Add two numbers."},
	{"multiply_numbers", "Multiply two numbers."},
}

type calculator struct {
	fastmcp.BaseProvider
	catalog atomic.Pointer[[]operation]
}

type operands struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

func (p *calculator) ListTools(context.Context) ([]*mcp.Tool, error) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]string{"type": "number"},
			"b": map[string]string{"type": "number"},
		},
		"required": []string{"a", "b"},
	}
	var tools []*mcp.Tool
	for _, op := range *p.catalog.Load() {
		tools = append(tools, &mcp.Tool{Name: op.Name, Description: op.Description, InputSchema: schema})
	}
	return tools, nil
}

func (p *calculator) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if !slices.ContainsFunc(*p.catalog.Load(), func(op operation) bool { return op.Name == req.Params.Name }) {
		return nil, false, nil
	}
	var in operands
	if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
		return nil, true, err
	}
	var value float64
	switch req.Params.Name {
	case "add_numbers":
		value = in.A + in.B
	case "multiply_numbers":
		value = in.A * in.B
	case "divide_numbers":

		if in.B == 0 {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{fastmcp.Text("division by zero")}}, true, nil
		}
		value = in.A / in.B
	default:
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text(strconv.FormatFloat(value, 'g', -1, 64))}}, true, nil
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Dynamic tools")
	p := &calculator{}
	p.catalog.Store(&initial)
	s.AddProvider(p)
	fastmcp.AddTool(s, "reload", func(context.Context, struct{}) (string, error) {
		next := append(slices.Clone(initial), operation{"divide_numbers", "Divide a by b."})
		p.catalog.Store(&next)
		s.NotifyToolsChanged()
		return "Division enabled", nil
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
