package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// blocker is a tool that reports progress "started" and then runs until
// it is released or its context ends.
type blocker struct {
	started chan struct{}
	release chan struct{}
	ended   chan error
	// ignoreCancel makes it run until it is released, whatever its
	// context does.
	ignoreCancel bool
}

func newBlocker() *blocker {
	return &blocker{started: make(chan struct{}, 8), release: make(chan struct{}), ended: make(chan error, 8)}
}

func (b *blocker) add(s *fastmcp.Server) {
	fastmcp.AddTool(s, "block", func(ctx context.Context, _ none) (string, error) {
		fastmcp.Progress(ctx, 1, 2, "")
		fastmcp.Progress(ctx, 1, 2, "started")
		b.started <- struct{}{}
		done := ctx.Done()
		if b.ignoreCancel {
			done = nil
		}
		select {
		case <-b.release:
			b.ended <- nil
			return "released", nil
		case <-done:
			b.ended <- ctx.Err()
			return "", ctx.Err()
		}
	})
}

// startBlock creates a task of "block" and waits for it to start.
func startBlock(t *testing.T, c *client.Client, b *blocker) *client.ToolTask {
	t.Helper()
	task, err := c.CallToolTask(t.Context(), "block", nil)
	if err != nil {
		t.Fatal(err)
	}
	<-b.started
	return task
}

func TestARunningTaskReportsItsProgressMessage(t *testing.T) {
	t.Parallel()
	b := newBlocker()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("block", tasks.Optional)), b.add))
	task := startBlock(t, c, b)

	got, err := task.Status(t.Context())
	close(b.release)

	if err != nil || got.Status != "working" || got.StatusMessage != "started" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCancellingARunningTaskCancelsItsContext(t *testing.T) {
	t.Parallel()
	b := newBlocker()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("block", tasks.Optional)), b.add))
	task := startBlock(t, c, b)

	if err := task.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	ended := <-b.ended
	got, err := task.Wait(t.Context(), "")

	if !errors.Is(ended, context.Canceled) || err != nil || got.Status != "cancelled" {
		t.Fatalf("got %+v, %v; the tool ended with %v", got, err, ended)
	}
}

func TestCancellingAWaitingTaskDropsItsRequests(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("pair", tasks.Optional)), addPair)
	cs := rawClient(t, s, true)
	task, keys := parked(t, s)

	if err := task.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	err := update(t.Context(), cs, task.ID(), map[string]any{keys["First?"]: accepted, keys["Second?"]: accepted})
	got, getErr := getTask(t.Context(), cs, task.ID())

	if err != nil || getErr != nil || got.Status != "cancelled" || got.InputRequests != nil {
		t.Fatalf("got %+v, %v, %v", got, err, getErr)
	}
}

func TestCancellingAnEndedTaskLeavesItAsItEnded(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum))
	task, err := c.CallToolTask(t.Context(), "sum", pair{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context(), ""); err != nil {
		t.Fatal(err)
	}

	cancelErr := task.Cancel(t.Context())
	got, err := task.Status(t.Context())

	if cancelErr != nil || err != nil || got.Status != "completed" {
		t.Fatalf("got %+v, %v, %v", got, cancelErr, err)
	}
}

func TestTasksBeyondTheConcurrencyWaitForASlot(t *testing.T) {
	t.Parallel()
	b := newBlocker()
	ext := tasks.New(tasks.Concurrency(1), tasks.Tool("block", tasks.Optional))
	c := fastmcptest.Connect(t, serve(t, ext, b.add))
	first := startBlock(t, c, b)
	second, err := c.CallToolTask(t.Context(), "block", nil)
	if err != nil {
		t.Fatal(err)
	}
	third, err := c.CallToolTask(t.Context(), "block", nil)
	if err != nil {
		t.Fatal(err)
	}

	// The third task is cancelled while it waits, so it never runs.
	if err = third.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	waiting, err := second.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b.release <- struct{}{}
	<-b.started
	b.release <- struct{}{}
	firstDone, err := first.Wait(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	secondDone, err := second.Wait(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	if waiting.Status != "working" || waiting.StatusMessage != "" || firstDone.Status != "completed" || secondDone.Status != "completed" {
		t.Fatalf("got %+v, then %+v and %+v", waiting, firstDone, secondDone)
	}
}

func TestShutdownCancelsRunningTasksAndForgetsEveryTask(t *testing.T) {
	t.Parallel()
	b := newBlocker()
	s := serve(t, tasks.New(tasks.Tool("block", tasks.Optional)), b.add)
	cs := rawClient(t, s, true)
	task := startBlock(t, fastmcptest.Connect(t, s), b)

	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	ended := <-b.ended
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := getTask(t.Context(), cs, task.ID())

	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !errors.Is(ended, context.Canceled) || !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v; the tool ended with %v", err, ended)
	}
}

func TestShutdownStopsWaitingForATaskThatIgnoresItsContext(t *testing.T) {
	t.Parallel()
	b := newBlocker()
	b.ignoreCancel = true
	s := serve(t, tasks.New(tasks.Tool("block", tasks.Optional)), b.add)
	startBlock(t, fastmcptest.Connect(t, s), b)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := s.Shutdown(ctx)
	close(b.release)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestACallBeforeStartIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("unstarted", fastmcp.WithExtension(tasks.New(tasks.Tool("sum", tasks.Optional))), fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	addSum(s)
	c := fastmcptest.Connect(t, s)

	_, err := c.CallToolTask(t.Context(), "sum", pair{1, 2})

	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != jsonrpc.CodeInternalError {
		t.Fatalf("got %v", err)
	}
}
