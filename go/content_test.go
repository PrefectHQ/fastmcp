package fastmcp_test

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestContentHelpersBuildWireContent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content mcp.Content
		want    string
	}{
		{"text", fastmcp.Text("hi"), `{"type":"text","text":"hi"}`},
		{"image", fastmcp.Image([]byte("png"), "image/png"), `{"type":"image","mimeType":"image/png","data":"cG5n"}`},
		{"audio", fastmcp.Audio([]byte("wav"), "audio/wav"), `{"type":"audio","mimeType":"audio/wav","data":"d2F2"}`},
		{
			"text file",
			fastmcp.File("notes.md", []byte("# Notes"), "text/markdown"),
			`{"type":"resource","resource":{"uri":"file:///notes.md","mimeType":"text/markdown","text":"# Notes"}}`,
		},
		{
			"binary file",
			fastmcp.File("report.pdf", []byte("%PDF"), "application/pdf"),
			`{"type":"resource","resource":{"uri":"file:///report.pdf","mimeType":"application/pdf","blob":"JVBERg=="}}`,
		},
		{
			"text file that is not UTF-8",
			fastmcp.File("latin1.txt", []byte{0xe9}, "text/plain"),
			`{"type":"resource","resource":{"uri":"file:///latin1.txt","mimeType":"text/plain","blob":"6Q=="}}`,
		},
		{
			"file name that needs escaping",
			fastmcp.File("a b/c#d.txt", []byte("x"), "text/plain"),
			`{"type":"resource","resource":{"uri":"file:///a%20b/c%23d.txt","mimeType":"text/plain","text":"x"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := wireJSON(t, tt.content); got != tt.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}
