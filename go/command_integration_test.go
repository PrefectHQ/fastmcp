package fastmcp_test

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// serveFlag turns the test binary into the server that the command tests
// start with client.Command. It is a flag, not an environment variable,
// because client.Command cannot set the child's environment, and setting
// the parent's would take t.Setenv, which parallel tests cannot call.
var serveFlag = flag.Bool("fastmcp.serve", false, "serve the integration server on stdio, then run no tests")

// crashFlag turns the test binary into a server that fails on start, and
// connectCrashingFlag into a client of one, so that a test can read what
// reaches the client's standard error.
var (
	crashFlag           = flag.Bool("fastmcp.crash", false, "write to standard error and exit 1, then run no tests")
	connectCrashingFlag = flag.Bool("fastmcp.connect-crashing", false, "connect to a server started with -fastmcp.crash, then run no tests")
)

// crashMessage is what a server started with -fastmcp.crash writes.
const crashMessage = "fastmcp test server: missing DATABASE_URL"

func TestMain(m *testing.M) {
	flag.Parse()
	switch {
	case *crashFlag:
		fmt.Fprintln(os.Stderr, crashMessage)
		os.Exit(1)
	case *connectCrashingFlag:
		exe, _ := os.Executable()
		_, err := client.Connect(context.Background(), client.Command(exe, "-fastmcp.crash", "-test.run=^$"))
		fmt.Println("connect:", err)
		os.Exit(0)
	case *serveFlag:
		if err := integrationServer().Run(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		// m.Run prints its summary to standard output, which the client
		// still reads as JSON-RPC, and a warning to standard error, which
		// reaches the parent's, where go test would read it as its own.
		devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Stdout, os.Stderr = devNull, devNull
	}
	// In the child, m.Run runs no tests, but under -cover it writes the
	// child's coverage counters to the parent's coverage directory, where
	// the parent merges them into its profile.
	os.Exit(m.Run())
}

// connectCommand starts the test binary as a server and connects to it.
// When the test ends it closes the client, which stops the server, and
// fails the test unless the server exited with status 0.
func connectCommand(t *testing.T, opts ...client.Option) *client.Client {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// An empty -test.gocoverdir is allowed when coverage is off.
	coverDir := flag.Lookup("test.gocoverdir").Value.String()
	target := client.Command(exe, "-fastmcp.serve", "-test.run=^$", "-test.gocoverdir="+coverDir)
	// Closing the client closes the server's input and waits for it to
	// exit before it sends SIGTERM. A child built with the race detector
	// and coverage, on a busy machine, can take longer than the SDK's
	// default of five seconds to write its counters and exit, and the test
	// checks that it exits cleanly, not how fast.
	command, _ := target.(*mcp.CommandTransport)
	command.TerminateDuration = time.Minute
	c, err := client.Connect(t.Context(), target, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("the server process did not exit cleanly: %v", err)
		}
	})
	return c
}

func TestCommandElicitsFromAChildProcess(t *testing.T) {
	t.Parallel()
	c := connectCommand(t, answerAda())
	for _, component := range componentCalls {
		t.Run(component.kind, func(t *testing.T) {
			t.Parallel()

			got, err := component.call(t.Context(), c, "greet")

			if err != nil || got != adaGreeted {
				t.Fatalf("got %q, %v; want %q", got, err, adaGreeted)
			}
		})
	}
}

func TestCommandDeliversLogsAndProgressFromAChildProcess(t *testing.T) {
	t.Parallel()
	r := fastmcptest.NewRecorder()
	c := connectCommand(t, r.Options()...)

	got, err := client.CallToolAs[string](t.Context(), c, "report", nil)

	if err != nil || got != "reported" {
		t.Fatalf("got %q, %v", got, err)
	}
	checkReported(t, r)
}

func TestCommandPassesTheServerStderrThrough(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd := exec.CommandContext(t.Context(), exe, "-fastmcp.connect-crashing", "-test.run=^$") //nolint:gosec // G204: the test binary itself
	cmd.Stderr = &stderr

	out, err := cmd.Output()

	if err != nil || !strings.HasPrefix(string(out), "connect: ") || !strings.Contains(stderr.String(), crashMessage) {
		t.Fatalf("stdout %q, stderr %q, %v", out, stderr.String(), err)
	}
}
