package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestEmbeddedFile(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.CallTool(t.Context(), "get_test_file_from_server", nil)
	if err != nil {
		t.Fatal(err)
	}
	file, ok := res.Content[0].(*mcp.EmbeddedResource)
	if !ok || file.Resource.Text != "go 1.26\n" {
		t.Fatalf("got %v", res.Content)
	}
}

func TestPDFFromLocalServer(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("%PDF-1.7")) }))
	t.Cleanup(upstream.Close)
	c := fastmcptest.Connect(t, fileServer(upstream.URL))
	res, err := c.CallTool(t.Context(), "get_test_pdf_from_url", nil)
	if err != nil {
		t.Fatal(err)
	}
	file, ok := res.Content[0].(*mcp.EmbeddedResource)
	if !ok || file.Resource.MIMEType != "application/pdf" || string(file.Resource.Blob) != "%PDF-1.7" {
		t.Fatalf("got %v", res.Content)
	}
}
