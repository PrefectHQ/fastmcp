// Command qr-server shows a fixed QR code for https://gofastmcp.com/.
package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

//go:embed fastmcp.png
var code []byte

const view = "ui://qr-server/view.html"

func newServer() *fastmcp.Server {
	s := fastmcp.New("QR server")
	fastmcp.AddTool(s, "generate_qr", func(context.Context, struct{}) (*mcp.ImageContent, error) {
		return fastmcp.Image(code, "image/png"), nil
	}, fastmcp.UI(view), fastmcp.Description("Return the QR code for https://gofastmcp.com/."), fastmcp.ReadOnly())
	fastmcp.AddResource(s, view, func(context.Context) (string, error) {
		return `<!doctype html><title>FastMCP</title><img alt="QR code for https://gofastmcp.com/" src="data:image/png;base64,` + base64.StdEncoding.EncodeToString(code) + `">`, nil
	}, fastmcp.MIMEType(fastmcp.MIMETypeApp))
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
