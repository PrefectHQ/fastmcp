package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// listMemo keeps the tool list it last saw, and serves it until the
// server's lists change. It serves every caller the same list, which is
// right only for a server without per-caller visibility or auth checks.
type listMemo struct {
	fastmcp.BaseMiddleware
	mu         sync.Mutex
	generation uint64
	tools      *mcp.ListToolsResult
	lists      int
}

func (m *listMemo) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	generation := fastmcp.ChangeGeneration(ctx)
	if m.tools != nil && m.generation == generation {
		return m.tools, nil
	}
	tools, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	m.generation, m.tools = generation, tools
	m.lists++
	return tools, nil
}

func ExampleChangeGeneration() {
	memo := &listMemo{}
	s := fastmcp.New("memo", fastmcp.WithMiddleware(memo))
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	for range 2 {
		if _, err = c.ListTools(ctx); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Println("lists computed:", memo.lists)

	s.Disable(fastmcp.Match{Names: []string{"ping"}})
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("lists computed:", memo.lists, "tools:", len(tools))
	_ = c.Close()
	// Output:
	// lists computed: 1
	// lists computed: 2 tools: 0
}
