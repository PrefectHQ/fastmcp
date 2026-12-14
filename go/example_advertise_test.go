package fastmcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// costExtension advertises what each tool costs to call, in a field of
// its own.
type costExtension struct{ fastmcp.BaseExtension }

func (costExtension) Identifier() string { return "com.example/cost" }

func (costExtension) AdvertiseTool(_ context.Context, tool *mcp.Tool) map[string]any {
	return map[string]any{"x-cost": len(tool.Name)}
}

// listToolsJSON posts tools/list to the server at url and returns the
// tools the answer holds, as JSON.
func listToolsJSON(url string) string {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientInfo":{"name":"example","version":"0"},` +
		`"io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/list")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	_, data, _ := strings.Cut(string(raw), "data: ")
	var answer struct {
		Result struct{ Tools json.RawMessage }
	}
	if err := json.Unmarshal([]byte(data), &answer); err != nil {
		log.Fatal(err)
	}
	return string(answer.Result.Tools)
}

func ExampleToolAdvertiser() {
	s := fastmcp.New("demo", fastmcp.WithExtension(costExtension{}))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in struct{}) (struct{}, error) { return in, nil })
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	fmt.Println(listToolsJSON(web.URL))
	// Output: [{"_meta":{"fastmcp":{"tags":[]}},"inputSchema":{"type":"object","additionalProperties":false},"name":"echo","outputSchema":{"type":"object","additionalProperties":false},"x-cost":4}]
}

func ExampleServer_Extension() {
	s := fastmcp.New("demo", fastmcp.WithExtension(costExtension{}))

	_, found := s.Extension("com.example/cost")
	_, other := s.Extension("com.example/other")
	fmt.Println(found, other)
	// Output: true false
}

// whereServed is a tool that says which mounted server serves the tool
// it is given, and that server's name for it.
func whereServed(ctx context.Context, in struct{ Tool string }) (string, error) {
	s, _ := fastmcp.ServerFrom(ctx)
	child, name, ok := s.MountedTool(ctx, in.Tool)
	if !ok {
		return "not mounted", nil
	}
	return child.Name() + " serves it as " + name, nil
}

func ExampleServer_MountedTool() {
	child := fastmcp.New("weather")
	fastmcp.AddTool(child, "forecast", func(context.Context, struct{}) (string, error) { return "sunny", nil })
	parent := fastmcp.New("parent")
	fastmcp.AddTool(parent, "where", whereServed)
	parent.Mount(child, fastmcp.WithNamespace("wx"))

	ctx := context.Background()
	c, err := client.Connect(ctx, parent.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	for _, tool := range []string{"wx_forecast", "where"} {
		got, err := client.CallToolAs[string](ctx, c, "where", map[string]any{"Tool": tool})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(got)
	}
	_ = c.Close()
	// Output:
	// weather serves it as forecast
	// not mounted
}
