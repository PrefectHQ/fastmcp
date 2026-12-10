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
