package fastmcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// slowServer has a tool, slow, that waits for its context and has a
// timeout of 20 milliseconds.
func slowServer() *fastmcp.Server {
	s := fastmcp.New("slow")
	fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, fastmcp.Timeout(20*time.Millisecond))
	return s
}

func TestAMountedToolTimesOutAsItDoesOnItsOwn(t *testing.T) {
	t.Parallel()
	timedOut := make(chan bool, 1)
	parent := fastmcp.New("parent", fastmcp.WithMiddleware(timeoutWatcher{timedOut: timedOut}))
	parent.Mount(slowServer(), fastmcp.WithNamespace("ns"))

	mounted := callTool(t, connect(t, parent), "ns_slow", nil)
	alone := callTool(t, connect(t, slowServer()), "slow", nil)

	if !mounted.IsError || textOf(t, mounted) != textOf(t, alone) || !<-timedOut {
		t.Fatalf("mounted %q, alone %q", textOf(t, mounted), textOf(t, alone))
	}
}

// readingServer has a resource, data://config, and a tool, read, that
// reads it in process, and records the methods its middleware sees.
func readingServer(j *journal) *fastmcp.Server {
	s := fastmcp.New("child", fastmcp.WithMiddleware(recordingMiddleware{name: "child", journal: j}))
	fastmcp.AddResource(s, "data://config", returns("debug=true", nil))
	fastmcp.AddTool(s, "read", func(ctx context.Context, _ struct{}) (string, error) {
		res, err := fastmcp.ReadResource(ctx, "data://config")
		if err != nil {
			return "", err
		}
		return res.Contents[0].Text, nil
	})
	return s
}

func TestAnInProcessCallInAMountedHandlerRunsTheMiddlewareOfTheChild(t *testing.T) {
	t.Parallel()
	var j journal
	parent := fastmcp.New("parent", fastmcp.WithMiddleware(recordingMiddleware{name: "parent", journal: &j}))
	parent.Mount(readingServer(&j), fastmcp.WithNamespace("ns"))

	res := callTool(t, connect(t, parent), "ns_read", nil)

	messages := slices.DeleteFunc(j.list(), func(e string) bool {
		return !strings.Contains(e, "message tools/call") && !strings.Contains(e, "message resources/read")
	})
	want := []string{"parent message tools/call", "child message tools/call", "child message resources/read"}
	if textOf(t, res) != "debug=true" || !slices.Equal(messages, want) {
		t.Fatalf("result %q, messages %q", textOf(t, res), messages)
	}
}

func TestInProcessCallsWorkWhileAnyHolderServes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		stop  func(parent, child *fastmcp.Server) func(context.Context) error
		serve func(parent, child *fastmcp.Server) (*fastmcp.Server, string)
	}{
		"the parent shuts down, the child serves on its own": {
			func(parent, _ *fastmcp.Server) func(context.Context) error { return parent.Shutdown },
			func(_, child *fastmcp.Server) (*fastmcp.Server, string) { return child, "read" },
		},
		"the child shuts down, the parent serves it": {
			func(_, child *fastmcp.Server) func(context.Context) error { return child.Shutdown },
			func(parent, _ *fastmcp.Server) (*fastmcp.Server, string) { return parent, "ns_read" },
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var j journal
			child := readingServer(&j)
			parent := fastmcp.New("parent")
			parent.Mount(child, fastmcp.WithNamespace("ns"))
			ctx := t.Context()
			startErr := errors.Join(child.Start(ctx), parent.Start(ctx), c.stop(parent, child)(ctx))
			served, tool := c.serve(parent, child)

			res := callTool(t, connect(t, served), tool, nil)

			if startErr != nil || res.IsError || textOf(t, res) != "debug=true" {
				t.Fatalf("result %q, %v", textOf(t, res), startErr)
			}
		})
	}
}

func TestInProcessCallsInAMountedChildStopWithItsLastHolder(t *testing.T) {
	t.Parallel()
	var j journal
	child := readingServer(&j)
	parent := fastmcp.New("parent")
	parent.Mount(child, fastmcp.WithNamespace("ns"))
	ctx := t.Context()
	err := errors.Join(child.Start(ctx), parent.Start(ctx), child.Shutdown(ctx), parent.Shutdown(ctx))

	res := callTool(t, connect(t, parent), "ns_read", nil)

	if err != nil || !res.IsError || !strings.Contains(textOf(t, res), "shut") {
		t.Fatalf("result %q, %v", textOf(t, res), err)
	}
}
