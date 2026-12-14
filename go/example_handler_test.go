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

// postInitialize sends url the initialize request that a client of
// revision 2025-11-25 opens with, adding header to the request, and returns
// the response status and body.
func postInitialize(url string, header map[string]string) (status, body string) {
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old-client","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(initialize))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		panic(err)
	}
	return resp.Status, strings.TrimSpace(string(data))
}

func ExampleServer_Handler_olderClient() {
	web := httptest.NewServer(fastmcp.New("notes").Handler())
	defer web.Close()

	status, body := postInitialize(web.URL, nil)
	fmt.Println(status)
	fmt.Println(body)
	// Output:
	// 400 Bad Request
	// {"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28"],"requested":"2025-11-25"}}}
}

func ExampleServer_Handler_olderClientHeader() {
	web := httptest.NewServer(fastmcp.New("notes").Handler())
	defer web.Close()

	status, body := postInitialize(web.URL, map[string]string{"MCP-Protocol-Version": "2025-11-25"})
	fmt.Println(status)
	fmt.Println(body)
	// Output:
	// 400 Bad Request
	// {"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28"],"requested":"2025-11-25"}}}
}

// originStatus posts to url as a browser page served from origin would,
// and reports whether the Origin check let the request through.
func originStatus(url, origin string) string {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(`{}`))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Origin", origin)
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

func ExampleAllowedOrigins() {
	s := fastmcp.New("notes")
	web := httptest.NewServer(s.Handler(fastmcp.AllowedOrigins("https://app.example.com")))
	defer web.Close()

	fmt.Println("app:", originStatus(web.URL, "https://app.example.com"))
	fmt.Println("another page:", originStatus(web.URL, "https://other.example.com"))
	// Output:
	// app: allowed
	// another page: refused
}

// hostStatus posts to url with the Host header set to host, and reports
// whether the Host check let the request through.
func hostStatus(url, host string) string {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(`{}`))
	if err != nil {
		panic(err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusMisdirectedRequest {
		return "refused"
	}
	return "allowed"
}

func ExampleAllowedHosts() {
	s := fastmcp.New("notes")
	web := httptest.NewServer(s.Handler(fastmcp.AllowedHosts("*.example.com")))
	defer web.Close()

	fmt.Println("mcp.example.com:", hostStatus(web.URL, "mcp.example.com"))
	fmt.Println("example.org:", hostStatus(web.URL, "example.org"))
	// Output:
	// mcp.example.com: allowed
	// example.org: refused
}

func ExampleHostOriginProtection() {
	s := fastmcp.New("notes")
	// Only do this behind a proxy that checks Host and Origin itself.
	web := httptest.NewServer(s.Handler(fastmcp.HostOriginProtection(false)))
	defer web.Close()

	fmt.Println("any host:", hostStatus(web.URL, "mcp.example.com"))
	// Output: any host: allowed
}

func ExampleHandlerOption() {
	// One option value can configure several handlers.
	app := fastmcp.AllowedOrigins("https://app.example.com")
	mux := http.NewServeMux()
	mux.Handle("/notes/mcp", fastmcp.New("notes").Handler(app))
	mux.Handle("/tasks/mcp", fastmcp.New("tasks").Handler(app))
	web := httptest.NewServer(mux)
	defer web.Close()

	fmt.Println("notes:", originStatus(web.URL+"/notes/mcp", "https://app.example.com"))
	fmt.Println("tasks:", originStatus(web.URL+"/tasks/mcp", "https://app.example.com"))
	// Output:
	// notes: allowed
	// tasks: allowed
}
