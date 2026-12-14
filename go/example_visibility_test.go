package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func status(context.Context, struct{}) (string, error) { return "OK", nil }

// newAdminServer returns a server with two admin tools and one public
// one.
func newAdminServer() *fastmcp.Server {
	s := fastmcp.New("ops")
	fastmcp.AddTool(s, "delete_everything", status, fastmcp.Tags("admin"))
	fastmcp.AddTool(s, "reset_system", status, fastmcp.Tags("admin"))
	fastmcp.AddTool(s, "get_status", status, fastmcp.Tags("public"))
	return s
}

func ExampleServer_Disable() {
	s := newAdminServer()
	s.Disable(fastmcp.Match{Tags: []string{"admin"}})
	printTools(s)
	// Output:
	// get_status
}

func ExampleServer_Enable() {
	s := newAdminServer()
	s.Disable(fastmcp.Match{Tags: []string{"admin"}})
	// A later rule overrides an earlier one where they overlap.
	s.Enable(fastmcp.Match{Names: []string{"reset_system"}})
	printTools(s)
	// Output:
	// get_status
	// reset_system
}

func ExampleServer_EnableOnly() {
	s := newAdminServer()
	s.EnableOnly(fastmcp.Match{Tags: []string{"public"}})
	printTools(s)
	// Output:
	// get_status
}

func ExampleMatch() {
	s := newAdminServer()
	// Criteria narrow each other: this disables reset_system only if it is
	// also tagged admin, which it is.
	s.Disable(fastmcp.Match{Names: []string{"reset_system"}, Tags: []string{"admin"}, Components: []string{"tool"}})
	printTools(s)
	// Output:
	// delete_everything
	// get_status
}

func ExampleComponentKey() {
	fmt.Println(fastmcp.ComponentKey("tool", "search", ""))
	fmt.Println(fastmcp.ComponentKey("tool", "search", "2.0"))
	fmt.Println(fastmcp.ComponentKey("resource", "data://user@example.com", ""))
	// Output:
	// tool:search@
	// tool:search@2.0
	// resource:data://user@example.com@
}

type queryArg struct {
	Query string `json:"query"`
}

// newSearchServer returns a server with versions 1.0 and 2.0 of a search
// tool.
func newSearchServer() *fastmcp.Server {
	s := fastmcp.New("search")
	fastmcp.AddTool(s, "search", func(_ context.Context, a queryArg) (string, error) {
		return "v1 results for " + a.Query, nil
	}, fastmcp.Versioned("1.0"))
	fastmcp.AddTool(s, "search", func(_ context.Context, a queryArg) (string, error) {
		return "v2 results for " + a.Query, nil
	}, fastmcp.Versioned("2.0"))
	return s
}

// callSearch calls the search tool of s, asking for version when it is
// not "".
func callSearch(s *fastmcp.Server, version string) {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	params := &mcp.CallToolParams{Name: "search", Arguments: queryArg{Query: "go"}}
	if version != "" {
		params.Meta = mcp.Meta{"fastmcp": map[string]any{"version": version}}
	}
	res, err := c.Session().CallTool(ctx, params)
	if err != nil {
		fmt.Println(err)
		return
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
}

func ExampleVersioned() {
	s := newSearchServer()
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Meta["fastmcp"])
	_ = c.Close()
	callSearch(s, "")
	callSearch(s, "1.0")
	callSearch(s, "3.0")
	// Output:
	// map[tags:[] version:2.0 versions:[2.0 1.0]]
	// v2 results for go
	// v1 results for go
	// calling "tools/call": unknown tool "search"
}

func ExampleComponentVersion() {
	meta := mcp.Meta{"fastmcp": map[string]any{"version": "2.0"}}
	fmt.Printf("%q %q\n", fastmcp.ComponentVersion(meta), fastmcp.ComponentVersion(nil))
	// Output:
	// "2.0" ""
}

func ExampleServer_AddVersionFilter() {
	s := newSearchServer()
	s.AddVersionFilter(fastmcp.VersionFilter{LT: "2.0"})
	callSearch(s, "")
	// Output:
	// v1 results for go
}

func ExampleVersionFilter() {
	s := newSearchServer()
	fastmcp.AddTool(s, "status", status)
	// Only versions from 2.0 on, and no unversioned components.
	s.AddVersionFilter(fastmcp.VersionFilter{GTE: "2.0", ExcludeUnversioned: true})
	printTools(s)
	// Output:
	// search
}

func ExampleServer_RemoveToolVersion() {
	s := newSearchServer()
	s.RemoveToolVersion("search", "2.0")
	callSearch(s, "")
	// Output:
	// v1 results for go
}
