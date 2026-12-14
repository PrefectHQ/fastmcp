// Command get-file serves a bundled file and optionally downloads a trusted PDF.
package main

import (
	"bytes"
	"context"
	"embed"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

//go:embed requirements.txt
var files embed.FS

type fileArgs struct {
	Path string `json:"path,omitempty" default:"requirements.txt"`
}

// Only the server operator can select the upstream URL.
func downloadPDF(url string) func(context.Context, struct{}) (*mcp.EmbeddedResource, error) {
	return func(ctx context.Context, _ struct{}) (*mcp.EmbeddedResource, error) {
		if url == "" {
			return nil, fastmcp.Errorf("set SAMPLE_PDF_URL to a trusted sample PDF")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil) //nolint:gosec // The URL comes from server configuration.
		if err != nil {
			return nil, err
		}
		downloader := &http.Client{Timeout: 10 * time.Second}
		resp, err := downloader.Do(req) //nolint:gosec // Only the operator selects this URL.
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fastmcp.Errorf("upstream returned %s", resp.Status)
		}
		const limit = 4 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return nil, err
		}
		if len(data) > limit || !bytes.HasPrefix(data, []byte("%PDF-")) {
			return nil, fastmcp.Errorf("expected a PDF up to 4 MiB")
		}
		return fastmcp.File("sample.pdf", data, "application/pdf"), nil
	}
}

func newServer() *fastmcp.Server {
	return fileServer(os.Getenv("SAMPLE_PDF_URL"))
}

func fileServer(url string) *fastmcp.Server {
	s := fastmcp.New("File Demo")
	fastmcp.AddTool(s, "get_test_file_from_server", func(_ context.Context, in fileArgs) (*mcp.EmbeddedResource, error) {
		data, err := files.ReadFile(in.Path)
		if err != nil {
			return nil, fastmcp.Errorf("unknown sample file")
		}
		return fastmcp.File(in.Path, data, "text/plain"), nil
	}, fastmcp.ReadOnly())
	fastmcp.AddTool(s, "get_test_pdf_from_url", downloadPDF(url), fastmcp.ReadOnly())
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
