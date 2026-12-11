package fastmcp_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// runInBackground runs s until ctx ends and returns the channel that
// receives Run's result.
func runInBackground(ctx context.Context, s *fastmcp.Server, opts ...fastmcp.RunOption) <-chan error {
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, opts...) }()
	return done
}

// quiet discards the server's own log messages, such as the line that
// announces HTTP serving.
func quiet() fastmcp.ServerOption {
	return fastmcp.WithLogger(slog.New(slog.DiscardHandler))
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// stdioPipes returns the reader and writer a server runs on and the client
// transport connected to them.
func stdioPipes() (io.ReadCloser, io.WriteCloser, *mcp.IOTransport) {
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	return serverIn, serverOut, &mcp.IOTransport{Reader: clientIn, Writer: clientOut}
}

func connectStdio(t *testing.T, transport *mcp.IOTransport) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// servingURL returns the URL from the server's log line that announces
// HTTP serving. It fails the test if Run returns before logging it.
func (h logRecorder) servingURL(t *testing.T, done <-chan error) string {
	t.Helper()
	for {
		select {
		case r := <-h.records:
			if url := urlAttr(r); url != "" {
				return url
			}
		case err := <-done:
			t.Fatalf("run returned %v before serving", err)
		}
	}
}

func urlAttr(r slog.Record) string {
	url := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "url" {
			url = a.Value.String()
		}
		return true
	})
	return url
}

func TestRunServesStdioUntilClientDisconnects(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("stdio", withTestStateKey())
	addNoopTool(s, "noop")
	in, out, transport := stdioPipes()
	done := runInBackground(t.Context(), s, fastmcp.WithIO(in, out))
	cs := connectStdio(t, transport)

	got, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil || len(got.Tools) != 1 {
		t.Fatalf("run returned %v; tools %+v", err, got.Tools)
	}
}

func TestRunStopsStdioWhenContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	in, out, transport := stdioPipes()
	done := runInBackground(ctx, fastmcp.New("stdio", withTestStateKey()), fastmcp.WithIO(in, out))
	connectStdio(t, transport)

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("got %v", err)
	}
}

func TestRunReportsBrokenStdio(t *testing.T) {
	t.Parallel()
	broken := errors.New("stdin broke")
	serverIn, clientOut := io.Pipe()
	_ = clientOut.CloseWithError(broken)
	_, serverOut := io.Pipe()

	err := fastmcp.New("stdio", withTestStateKey()).Run(t.Context(), fastmcp.WithIO(serverIn, serverOut))

	if !errors.Is(err, broken) {
		t.Fatalf("got %v", err)
	}
}

// connectOverOneConnection connects to url over a single HTTP connection.
// A client that sends its next request before its last connection is back
// in the pool dials another, which can end up unused; net/http counts a
// connection that has sent nothing as active for its first 5 seconds, so
// Shutdown waits out Run's 5-second timeout for it and Run fails. That
// happens only when the machine is busy, so a test that checks for a clean
// shutdown keeps to one connection.
func connectOverOneConnection(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	transport := ownTransport(t)
	transport.MaxConnsPerHost = 1
	return connectHTTPWith(t, url, &http.Client{Transport: transport})
}

func TestRunServesHTTPOnListenerUntilContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	s := fastmcp.New("web", withTestStateKey(), quiet())
	addNoopTool(s, "noop")
	ln := listen(t)
	done := runInBackground(ctx, s, fastmcp.WithListener(ln))
	cs := connectOverOneConnection(t, "http://"+ln.Addr().String()+"/mcp")

	got, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()

	if err := <-done; err != nil || len(got.Tools) != 1 {
		t.Fatalf("run returned %v; tools %+v", err, got.Tools)
	}
}

func TestRunAnswersNotFoundOffTheMCPPath(t *testing.T) {
	t.Parallel()
	ln := listen(t)
	runInBackground(t.Context(), fastmcp.New("web", withTestStateKey(), quiet()), fastmcp.WithListener(ln))
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: "http://" + ln.Addr().String() + "/other", MaxRetries: -1, HTTPClient: ownClient(t)}

	_, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})

	if err == nil {
		t.Fatal("connected off the MCP path")
	}
}

// env returns a getenv function that reads from vars.
func env(vars map[string]string) fastmcp.ServerOption {
	return fastmcp.WithEnv(func(key string) string { return vars[key] })
}

func TestRunReadsHTTPSettingsFromEnvironment(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger(), env(map[string]string{
		"FASTMCP_TRANSPORT":            "http",
		"FASTMCP_HOST":                 "127.0.0.1",
		"FASTMCP_PORT":                 "0",
		"FASTMCP_STREAMABLE_HTTP_PATH": "/custom",
	}))
	done := runInBackground(t.Context(), s)

	url := logs.servingURL(t, done)
	connectHTTP(t, url)

	if !strings.HasSuffix(url, "/custom") {
		t.Fatalf("serving at %s", url)
	}
}

func TestRunAcceptsStreamableHTTPTransportName(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger(), env(map[string]string{
		"FASTMCP_TRANSPORT": "streamable-http",
		"FASTMCP_PORT":      "0",
	}))
	done := runInBackground(t.Context(), s)

	connectHTTP(t, logs.servingURL(t, done))
}

func TestRunHTTPOptionOverridesEnvironmentAddress(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger(), env(map[string]string{
		"FASTMCP_TRANSPORT": "stdio",
		"FASTMCP_HOST":      "host.invalid",
		"FASTMCP_PORT":      "1",
	}))
	done := runInBackground(t.Context(), s, fastmcp.HTTP("127.0.0.1:0"))

	connectHTTP(t, logs.servingURL(t, done))
}

func TestRunIOOptionOverridesEnvironmentTransport(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("stdio", withTestStateKey(), env(map[string]string{
		"FASTMCP_TRANSPORT": "http",
		"FASTMCP_HOST":      "host.invalid",
	}))
	in, out, transport := stdioPipes()
	runInBackground(t.Context(), s, fastmcp.WithIO(in, out))
	cs := connectStdio(t, transport)

	if _, err := cs.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestRunRejectsUnknownEnvironmentTransport(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("s", withTestStateKey(), env(map[string]string{"FASTMCP_TRANSPORT": "sse"}))

	err := s.Run(t.Context())

	want := `fastmcp: FASTMCP_TRANSPORT is "sse"; want "stdio", "http", or "streamable-http"`
	if err == nil || err.Error() != want {
		t.Fatalf("got %v", err)
	}
}

func TestRunReportsListenFailure(t *testing.T) {
	t.Parallel()

	err := fastmcp.New("s", withTestStateKey(), quiet()).Run(t.Context(), fastmcp.HTTP("127.0.0.1:-1"))

	if err == nil {
		t.Fatal("listened on an invalid address")
	}
}

func TestRunReportsServeFailure(t *testing.T) {
	t.Parallel()
	ln := listen(t)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	err := fastmcp.New("s", withTestStateKey(), quiet()).Run(t.Context(), fastmcp.WithListener(ln))

	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("got %v", err)
	}
}

// addBlockingTool registers a tool that closes started when it runs and
// then waits for its request to end.
func addBlockingTool(s *fastmcp.Server, started chan<- struct{}) {
	s.MCP().AddTool(&mcp.Tool{Name: "block", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			close(started)
			<-ctx.Done()
			return &mcp.CallToolResult{}, nil
		})
}

func TestRunReportsShutdownTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	s := fastmcp.New("web", withTestStateKey(), quiet())
	started := make(chan struct{})
	addBlockingTool(s, started)
	ln := listen(t)
	done := runInBackground(ctx, s, fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(time.Nanosecond))
	cs := connectHTTP(t, "http://"+ln.Addr().String()+"/mcp")
	called := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "block"})
		called <- err
	}()
	<-started

	cancel()

	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if err := <-called; err == nil {
		t.Fatal("the blocked call succeeded after shutdown")
	}
}

func TestRunWaitsForHandlersThatIgnoreTheirContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger())
	started, release := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	fastmcp.AddTool(s, "stuck", func(context.Context, struct{}) (string, error) {
		close(started)
		<-release
		finished.Store(true)
		return "", nil
	})
	ln := listen(t)
	done := runInBackground(ctx, s, fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(time.Nanosecond))
	cs := connectHTTP(t, logs.servingURL(t, done))
	go func() { _, _ = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "stuck"}) }()
	<-started

	cancel()
	logs.waitFor(t, done, "fastmcp: waiting for handlers to return")
	close(release)

	if err := <-done; !errors.Is(err, context.DeadlineExceeded) || !finished.Load() {
		t.Fatalf("Run returned %v; handler finished: %v", err, finished.Load())
	}
}

// waitFor reads records until one has the message msg. It fails the test
// if Run returns first.
func (h logRecorder) waitFor(t *testing.T, done <-chan error, msg string) {
	t.Helper()
	for {
		select {
		case r := <-h.records:
			if r.Message == msg {
				return
			}
		case err := <-done:
			t.Fatalf("Run returned %v before logging %q", err, msg)
		}
	}
}

func TestRunWarnsOnceAboutRandomStateKeyOverHTTP(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	logs := newLogRecorder()
	s := fastmcp.New("web", withRandomStateKey(), logs.logger())
	ln := listen(t)
	done := runInBackground(ctx, s, fastmcp.WithListener(ln))
	cs := connectOverOneConnection(t, "http://"+ln.Addr().String()+"/mcp")
	if _, err := cs.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if got := logs.warnings(); got != 1 {
		t.Fatalf("got %d warnings", got)
	}
}

func TestRunDoesNotWarnAboutRandomStateKeyOverStdio(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("stdio", withRandomStateKey(), logs.logger())
	in, out, transport := stdioPipes()
	done := runInBackground(t.Context(), s, fastmcp.WithIO(in, out))
	cs := connectStdio(t, transport)
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if got := logs.warnings(); got != 0 {
		t.Fatalf("got %d warnings", got)
	}
}
