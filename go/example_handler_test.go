package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleServer_Handler() {
	s := fastmcp.New("notes")
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler())
	web := httptest.NewServer(mux)

	c := mcp.NewClient(&mcp.Implementation{Name: "example", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: web.URL + "/mcp"},
		&mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(cs.InitializeResult().ServerInfo.Name)

	_ = cs.Close()
	web.Close()
	// Output: notes
}
