package main

import (
	"bytes"
	"image/png"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestSampleColors(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[palette](t.Context(), c, "analyze_colors", nil)
	if err != nil || got.TotalPixels != 10000 || got.TopColors[0].Count != 7500 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestScreenImage(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.CallTool(t.Context(), "take_screenshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	block, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || block.MIMEType != "image/png" {
		t.Fatalf("got %v", res.Content)
	}
	info, err := png.DecodeConfig(bytes.NewReader(block.Data))
	if err != nil || info.Width != 100 || info.Height != 100 {
		t.Fatalf("got %v, %v", info, err)
	}
}
