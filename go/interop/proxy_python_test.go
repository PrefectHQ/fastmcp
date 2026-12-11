//go:build interop

package interop_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

const proxyScript = "testdata/proxy_python.py"

// proxyBackendEnv makes the test binary serve proxyBackend on stdio
// instead of running tests, so Python's proxy can start it.
const proxyBackendEnv = "FASTMCP_INTEROP_SERVE_PROXY_BACKEND"

func init() {
	if os.Getenv(proxyBackendEnv) == "1" {
		if err := proxyBackend().Run(context.Background()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}
}

// proxyBackend is the Go server behind Python's proxy.
func proxyBackend() *fastmcp.Server {
	s := fastmcp.New("Go Backend")
	fastmcp.AddTool(s, "work", func(ctx context.Context, a cityArgs) (string, error) {
		fastmcp.Progress(ctx, 1, 2, "half")
		fastmcp.Logger(ctx).Info("working on " + a.City)
		return "Sunny in " + a.City, nil
	})
	fastmcp.AddTool(s, "fail", func(context.Context, none) (string, error) { return "", errors.New("failed") })
	fastmcp.AddResource(s, "data://cities", func(context.Context) (string, error) { return "London, Paris", nil })
	fastmcp.AddResourceTemplate(s, "data://cities/{city}", func(_ context.Context, a cityArgs) (string, error) {
		return "About " + a.City, nil
	})
	fastmcp.AddPrompt(s, "brief", func(_ context.Context, a cityArgs) (string, error) { return "Brief for " + a.City, nil })
	return s
}

func TestPythonProxyServesAGoBackend(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// G204: every argument is a constant of this test or the path of its
	// own binary.
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", proxyScript, "proxy", self) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}
	want := map[string]any{
		"tools":              []any{"fail", "work"},
		"resources":          []any{"data://cities"},
		"templates":          []any{"data://cities/{city}"},
		"prompts":            []any{"brief"},
		"work":               "Sunny in Oslo",
		"data://cities":      "London, Paris",
		"data://cities/Rome": "About Rome",
		"brief":              "Brief for Kyiv",
		"fail":               true,
		"progress":           []any{"half"},
		// Python FastMCP 4.2.8's proxy drops the log messages of every
		// stdio backend, a Python one too, so none arrive.
		"logs": []any{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// startPythonBackend serves the Python backend and returns its URL. It
// prints the port it listens on as its first line, and stops when the
// test ends.
func startPythonBackend(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithCancel(timeout(t))
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", proxyScript, "serve")
	cmd.Stderr = t.Output()
	// uv passes an interrupt on to Python; a kill would reach only uv.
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
		t.Fatalf("the backend printed no port: %v", err)
	}
	return "http://127.0.0.1:" + strings.TrimSpace(port) + "/mcp"
}

// tenantHeader sends X-Tenant with every request.
type tenantHeader struct{}

func (tenantHeader) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Tenant", "acme")
	return http.DefaultTransport.RoundTrip(req)
}

func TestGoProxyServesAPythonBackend(t *testing.T) {
	t.Parallel()
	proxy := fastmcp.NewProxy("Go Proxy", fastmcp.ProxyURL(startPythonBackend(t)))
	front := httptest.NewServer(proxy.Handler())
	t.Cleanup(front.Close)
	rec := fastmcptest.NewRecorder()
	opts := append(rec.Options(), client.WithElicitationHandler(answerWith("hi")))
	ctx := timeout(t)
	c, err := client.Connect(ctx, client.HTTP(front.URL, client.WithHTTPClient(&http.Client{Transport: tenantHeader{}})), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	text := func(res *mcp.CallToolResult, callErr error) string {
		if callErr != nil {
			t.Fatal(callErr)
		}
		return firstText(res)
	}
	read := func(uri string) string {
		res, readErr := c.ReadResource(ctx, uri)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return res.Contents[0].Text
	}
	prompt, err := c.GetPrompt(ctx, "brief", map[string]string{"city": "Kyiv"})
	if err != nil {
		t.Fatal(err)
	}
	brief, _ := prompt.Messages[0].Content.(*mcp.TextContent)
	got := map[string]string{
		"instructions":       c.Instructions(),
		"work":               text(c.CallTool(ctx, "work", map[string]any{"city": "Oslo"})),
		"ask":                text(c.CallTool(ctx, "ask", map[string]any{"question": "Say hi"})),
		"tenant":             text(c.CallTool(ctx, "tenant", nil)),
		"data://cities":      read("data://cities"),
		"data://cities/Rome": read("data://cities/Rome"),
		"brief":              brief.Text,
	}
	want := map[string]string{
		"instructions":       "Served by Python behind a proxy.",
		"work":               "Sunny in Oslo",
		"ask":                "accept: hi",
		"tenant":             "acme",
		"data://cities":      "London, Paris",
		"data://cities/Rome": "About Rome",
		"brief":              "Brief for Kyiv",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if err := rec.Wait(ctx, 2); err != nil {
		t.Fatal(err)
	}
	progress, logs := rec.Progress(), rec.Logs()
	if len(progress) != 1 || progress[0].Message != "half" || len(logs) != 1 {
		t.Fatalf("got progress %v and logs %v", progress, logs)
	}
}

func TestGoCommandProxyServesAPythonBackend(t *testing.T) {
	t.Parallel()
	proxy := fastmcp.NewProxy("Go Proxy", fastmcp.ProxyCommand("uv", []string{"run", "--quiet", "--script", proxyScript, "stdio"}))
	ctx := timeout(t)
	if err := proxy.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Shutdown(context.Background()) })
	rec := fastmcptest.NewRecorder()
	c := fastmcptest.Connect(t, proxy, rec.Options()...)
	for _, city := range []string{"Oslo", "Lima"} {
		res, err := c.CallTool(ctx, "work", map[string]any{"city": city})
		if err != nil {
			t.Fatal(err)
		}
		if got := firstText(res); got != "Sunny in "+city {
			t.Fatalf("got %q", got)
		}
	}
	if err := rec.Wait(ctx, 4); err != nil {
		t.Fatal(err)
	}
	progress, logs := rec.Progress(), rec.Logs()
	if len(progress) != 2 || len(logs) != 2 {
		t.Fatalf("got progress %v and logs %v", progress, logs)
	}
}
