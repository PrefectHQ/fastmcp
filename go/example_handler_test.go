package fastmcp_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleServer_Handler() {
	s := fastmcp.New("notes")
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	web := httptest.NewServer(mux)
	defer web.Close()

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL+"/mcp"))
	if err != nil {
		panic(err)
	}

	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()
	// Output: notes
}

func ExampleServer_Handler_olderClient() {
	web := httptest.NewServer(fastmcp.New("notes").Handler())
	defer web.Close()

	ctx := context.Background()
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old-client","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, web.URL, strings.NewReader(initialize))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Status)
	fmt.Println(string(body))
	// Output:
	// 400 Bad Request
	// {"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"legacy protocol version requests are not supported by this server","data":{"supported":["2026-07-28"],"requested":""}}}
}

// originStatus posts to url as a browser page served from origin would,
// and reports whether the cross-origin check let the request through.
func originStatus(url, origin string) string {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(`{}`))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Sec-Fetch-Site", "same-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return "refused"
	}
	return "allowed"
}

func ExampleTrustedOrigins() {
	s := fastmcp.New("notes")
	web := httptest.NewServer(s.Handler(fastmcp.TrustedOrigins("http://localhost:6274")))
	defer web.Close()

	fmt.Println("MCP Inspector:", originStatus(web.URL, "http://localhost:6274"))
	fmt.Println("another page:", originStatus(web.URL, "http://localhost:3000"))
	// Output:
	// MCP Inspector: allowed
	// another page: refused
}

func ExampleHandlerOption() {
	// One option value can configure several handlers.
	inspector := fastmcp.TrustedOrigins("http://localhost:6274")
	mux := http.NewServeMux()
	mux.Handle("/notes/mcp", fastmcp.New("notes").Handler(inspector))
	mux.Handle("/tasks/mcp", fastmcp.New("tasks").Handler(inspector))
	web := httptest.NewServer(mux)
	defer web.Close()

	fmt.Println("notes:", originStatus(web.URL+"/notes/mcp", "http://localhost:6274"))
	fmt.Println("tasks:", originStatus(web.URL+"/tasks/mcp", "http://localhost:6274"))
	// Output:
	// notes: allowed
	// tasks: allowed
}
