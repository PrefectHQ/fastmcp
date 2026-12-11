//go:build interop

//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package interop_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
)

const serverScript = "testdata/client_python_server.py"

// startPython runs the Python server, which requires a bearer token, and
// returns its URL. The server prints the port it listens on as its first
// line, and stops when the test ends.
func startPython(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithCancel(timeout(t))
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", serverScript)
	cmd.Stderr = t.Output()
	// uv starts Python as a child and passes an interrupt on to it, but a
	// kill reaches only uv and leaves Python holding the output pipes.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	port, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("the server printed no port: %v", err)
	}
	return "http://127.0.0.1:" + strings.TrimSpace(port) + "/mcp"
}

func answerWith(text string) func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": text}}, nil
	}
}

// model answers every sampling request with the text of its first message.
func model(_ context.Context, messages []*mcp.SamplingMessage, _ *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
	prompt := ""
	if text, ok := messages[0].Content.(*mcp.TextContent); ok {
		prompt = text.Text
	}
	return &mcp.CreateMessageResult{Model: "stub", Role: "assistant", Content: &mcp.TextContent{Text: "echo " + prompt}}, nil
}

func TestPythonServerRefusesAClientWithoutTheToken(t *testing.T) {
	t.Parallel()
	url := startPython(t)

	_, err := client.Connect(timeout(t), client.HTTP(url))

	if err == nil {
		t.Fatal("connected without a token")
	}
}

func TestGoClientAnswersPythonServerRequests(t *testing.T) {
	t.Parallel()
	url := startPython(t)
	ctx := timeout(t)
	c, err := client.Connect(ctx, client.HTTP(url, client.WithBearerToken("s3cret")),
		client.WithSamplingHandler(model),
		client.WithElicitationHandler(answerWith("blue")),
		client.WithRoots(&mcp.Root{URI: "file:///work", Name: "work"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"sample", map[string]any{"prompt": "hello"}, "echo hello"},
		{"ask", map[string]any{"question": "Colour?"}, "accept: blue"},
		{"roots", nil, "file:///work"},
	}
	for _, tc := range cases {
		res, err := c.CallTool(ctx, tc.tool, tc.args)
		got := ""
		if err == nil {
			got = firstText(res)
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.tool, got, err, tc.want)
		}
	}
	if c.Instructions() != "Served by Python FastMCP." {
		t.Errorf("instructions %q", c.Instructions())
	}
}

// firstText returns the text of a result's first content block. Python
// FastMCP also sends a tool's string result as structured content, which
// CallToolAs would decode as an object.
func firstText(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	if text == nil {
		return ""
	}
	return text.Text
}
