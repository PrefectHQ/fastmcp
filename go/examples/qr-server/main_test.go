package main

import (
	"bytes"
	"image/png"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestServer(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ui, ok := tools[0].Meta["ui"].(map[string]any)
	if !ok || ui["resourceUri"] != "ui://qr-server/view.html" {
		t.Fatalf("unexpected UI %v", ui)
	}
	result, err := c.CallTool(t.Context(), "generate_qr", nil)
	if err != nil {
		t.Fatal(err)
	}
	image, ok := result.Content[0].(*mcp.ImageContent)
	if !ok || image.MIMEType != "image/png" {
		t.Fatal("expected PNG")
	}
	if _, err = png.Decode(bytes.NewReader(image.Data)); err != nil {
		t.Fatal(err)
	}
	page, err := c.ReadResource(t.Context(), "ui://qr-server/view.html")
	if err != nil {
		t.Fatal(err)
	}
	if page.Contents[0].MIMEType != fastmcp.MIMETypeApp || !strings.Contains(page.Contents[0].Text, "data:image/png;base64,") {
		t.Fatal("missing QR page")
	}
}
