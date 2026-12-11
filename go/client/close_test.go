package client_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// busyServer serves the events of events_test.go and the tasks of
// tasks_test.go. It signals on held when a poll hangs, and on hung when a
// task's tasks/get does.
func busyServer(t *testing.T, held, hung chan<- struct{}) *fastmcp.Server {
	t.Helper()
	runner := newTaskRunner()
	runner.hung, runner.testDone = hung, t.Context().Done()
	s := started(t,
		fastmcp.WithExtension(eventFeed{testDone: t.Context().Done(), state: &feedState{held: held}}),
		fastmcp.WithExtension(runner))
	addTool(s, "hanging", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	return s
}

func TestCloseEndsWhatTheClientStarted(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			held, hung := make(chan struct{}, 1), make(chan struct{}, 2)
			c := tr.Connect(t, busyServer(t, held, hung), client.WithEventsExtension())
			pushed, err := c.SubscribeEvents(t.Context(), "builds", nil, "")
			if err != nil {
				t.Fatal(err)
			}
			polled, err := c.SubscribeEvents(t.Context(), "polled", nil, "h")
			if err != nil {
				t.Fatal(err)
			}
			task, err := c.CallToolTask(t.Context(), "hanging", nil)
			if err != nil {
				t.Fatal(err)
			}
			called, waited := make(chan error, 1), make(chan error, 1)
			go func() {
				_, err := c.CallTool(t.Context(), "hanging", nil)
				called <- err
			}()
			go func() {
				_, err := task.Wait(t.Context(), "")
				waited <- err
			}()
			<-held
			<-hung
			<-hung

			closed := c.Close()

			_, late := c.SubscribeEvents(t.Context(), "builds", nil, "")
			got := fmt.Sprint(closed,
				errors.Is(pushed.Err(), mcp.ErrConnectionClosed),
				errors.Is(polled.Err(), mcp.ErrConnectionClosed),
				errors.Is(<-called, mcp.ErrConnectionClosed),
				errors.Is(<-waited, mcp.ErrConnectionClosed),
				errors.Is(late, mcp.ErrConnectionClosed))
			if got != "<nil> true true true true true" {
				t.Fatalf("got %s", got)
			}
		})
	}
}
