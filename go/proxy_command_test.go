package fastmcp_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// serveBackendArg makes the test binary serve commandBackend on stdio
// instead of running tests, so a proxy can start it as a command.
// hangArg makes it a program that starts and never answers, and never
// exits until it is killed. It first connects to the TCP address in
// hangDialEnv, so a test learns that it runs and, when the connection
// ends, that it has exited.
const (
	serveBackendArg = "fastmcp-proxy-backend"
	hangArg         = "fastmcp-proxy-hang"
	hangDialEnv     = "FASTMCP_PROXY_HANG_DIAL"
)

func init() {
	if len(os.Args) != 2 {
		return
	}
	switch os.Args[1] {
	case serveBackendArg:
		if err := commandBackend().Run(context.Background()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	case hangArg:
		// G704: the address is the test's own listener.
		if _, err := net.Dial("tcp", os.Getenv(hangDialEnv)); err != nil { //nolint:gosec,noctx // see above
			log.Fatal(err)
		}
		select {}
	}
}

// commandBackend is chattyServer with newWeather's forecast and a tool
// that ends the program.
func commandBackend() *fastmcp.Server {
	s := chattyServer()
	fastmcp.AddTool(s, "forecast", func(_ context.Context, a cityArg) (string, error) {
		return "Sunny in " + a.City, nil
	})
	fastmcp.AddTool(s, "exit", func(context.Context, proxyNone) (string, error) {
		os.Exit(0)
		return "", nil
	})
	fastmcp.AddTool(s, "env", func(context.Context, proxyNone) ([]string, error) {
		var names []string
		for _, kv := range os.Environ() {
			name, _, _ := strings.Cut(kv, "=")
			names = append(names, name)
		}
		return names, nil
	})
	fastmcp.AddTool(s, "cwd", func(context.Context, proxyNone) (string, error) { return os.Getwd() })
	fastmcp.AddTool(s, "cwdName", func(context.Context, proxyNone) (string, error) {
		dir, err := os.Getwd()
		name := filepath.Base(dir)
		// MkdirTemp adds random digits to the pattern.
		return strings.TrimRight(name, "0123456789"), err
	})
	fastmcp.AddTool(s, "region", func(context.Context, proxyNone) (string, error) { return os.Getenv("REGION"), nil })
	// A change announced before the proxy listens reaches no one, so grow
	// waits for the proxy's listen.
	acked := listenAcks(s)
	fastmcp.AddTool(s, "grow", func(ctx context.Context, _ proxyNone) (string, error) {
		select {
		case <-acked:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		fastmcp.AddTool(s, "grown", func(context.Context, proxyNone) (string, error) { return "grown", nil })
		fastmcp.AddResource(s, "data://grown", returns("grown", nil))
		fastmcp.AddPrompt(s, "grown", func(context.Context, proxyNone) (string, error) { return "grown", nil })
		return "grew", nil
	})
	return s
}

// commandProxy returns a started proxy to the test binary's backend,
// shut down when the test ends.
func commandProxy(t *testing.T, opts ...fastmcp.ProxyCommandOption) *fastmcp.Server {
	t.Helper()
	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyCommand(testBinary(t), []string{serveBackendArg}, opts...))
	if err := proxy.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := proxy.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return proxy
}

func TestACommandProxyForwardsProgressAndLogsInOrder(t *testing.T) {
	t.Parallel()
	rec := fastmcptest.NewRecorder()
	c := fastmcptest.Connect(t, commandProxy(t), rec.Options()...)
	for range 3 {
		if _, err := c.CallTool(t.Context(), "work", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Wait(t.Context(), 9); err != nil {
		t.Fatal(err)
	}
	if got := len(rec.Progress()) + len(rec.Logs()); got != 9 {
		t.Fatalf("got %d notifications, want 9", got)
	}
}

func TestACommandProxyStartsTheProgramAgainAfterItExits(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, commandProxy(t))
	ctx := t.Context()
	if _, err := c.CallTool(ctx, "exit", nil); err == nil {
		t.Fatal("the call that ended the program succeeded")
	}
	res, err := c.CallTool(ctx, "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := textOf(t, res); got != "worked" {
		t.Fatalf("got %q", got)
	}
}

// testBinary returns the path of the running test binary.
func testBinary(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

func TestACommandProxyPassesTheProgramOnlyAFewVariablesAndItsOwn(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, commandProxy(t, fastmcp.WithCommandEnv("FASTMCP_PROXY_EXTRA=1")))
	names, err := client.CallToolAs[[]string](t.Context(), c, "env", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The variables Python's MCP SDK passes on POSIX and on Windows, to
	// which Windows adds SYSTEMROOT for every child.
	allowed := []string{
		"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER",
		"APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATHEXT", "PROCESSOR_ARCHITECTURE",
		"SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE",
		"FASTMCP_PROXY_EXTRA",
	}
	for _, name := range names {
		if !slices.Contains(allowed, strings.ToUpper(name)) {
			t.Errorf("the program has %s", name)
		}
	}
	if !slices.Contains(names, "FASTMCP_PROXY_EXTRA") {
		t.Errorf("the program has only %v", names)
	}
}

func TestACommandProxyStartsTheProgramInTheDirectoryItIsGiven(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := fastmcptest.Connect(t, commandProxy(t, fastmcp.WithCommandDir(dir)))
	got, err := client.CallToolAs[string](t.Context(), c, "cwd", nil)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	if got, _ = filepath.EvalSymlinks(got); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestShutdownKillsACommandProgramThatNeverAnswers(t *testing.T) {
	t.Parallel()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	target := fastmcp.ProxyCommand(testBinary(t), []string{hangArg}, fastmcp.WithCommandEnv(hangDialEnv+"="+ln.Addr().String()))
	proxy := fastmcp.NewProxy("proxy", target)
	if err = proxy.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A client's discovery asks the backend for its instructions.
	discovered := make(chan struct{})
	go func() {
		defer close(discovered)
		if c, connectErr := client.Connect(t.Context(), proxy.InMemory()); connectErr == nil {
			_ = c.Close()
		}
	}()
	program, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// An ended context leaves Shutdown no time to wait, so it kills the
	// program at once.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	_ = proxy.Shutdown(ended)
	// The connection ends when the program does.
	if _, err = io.ReadAll(program); !peerGone(err) {
		t.Fatal(err)
	}
	<-discovered
}

// peerGone reports whether err, from reading a connection to the end, says
// the peer went away: Unix closes a killed process's socket, which reads
// as the end of the stream, and Windows resets it, which fails the read.
func peerGone(err error) bool {
	opErr, ok := errors.AsType[*net.OpError](err)
	return err == nil || ok && opErr.Op == "read"
}

func TestACommandProxyForwardsTheBackendsListChanges(t *testing.T) {
	t.Parallel()
	tools, resources, prompts := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	signal := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	proxy := commandProxy(t)
	acked := listenAcks(proxy)
	c := fastmcptest.Connect(t, proxy,
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) { signal(tools) }),
		client.WithResourceListChanged(func(context.Context, *mcp.ResourceListChangedRequest) { signal(resources) }),
		client.WithPromptListChanged(func(context.Context, *mcp.PromptListChangedRequest) { signal(prompts) }),
	)
	<-acked
	ctx := t.Context()
	// The first call starts the program, and the proxy caches its tools.
	if _, err := c.CallTool(ctx, "work", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "grow", nil); err != nil {
		t.Fatal(err)
	}
	<-tools
	<-resources
	<-prompts
	got, err := client.CallToolAs[string](ctx, c, "grown", nil)
	if err != nil || got != "grown" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// panics reports whether f panics.
func panics(f func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	f()
	return false
}

func TestWithCommandEnvRefusesAMalformedEntry(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"EXTRA=1":  false,
		"EMPTY=":   false,
		"A=b=c":    false,
		"NOEQUALS": true,
		"=value":   true,
		"A\x00B=1": true,
		"A=b\x00c": true,
	}
	for entry, want := range cases {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			if got := panics(func() { fastmcp.WithCommandEnv(entry) }); got != want {
				t.Fatalf("panicked %v, want %v", got, want)
			}
		})
	}
}
