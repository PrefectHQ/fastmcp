package fastmcptest_test

import (
	"context"
	"fmt"
	"runtime"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// fakeTB records a fatal failure instead of failing the real test. Like
// testing.T, its Fatalf stops the calling goroutine, so it must run off the
// test's goroutine.
type fakeTB struct {
	testing.TB
	ctx   context.Context
	fatal string
}

func (f *fakeTB) Helper()                  {}
func (f *fakeTB) Context() context.Context { return f.ctx }

func (f *fakeTB) Fatalf(format string, args ...any) {
	f.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestConnectReturnsAWorkingClient(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, fastmcp.New("notes"))

	tools, err := c.ListTools(t.Context())

	if err != nil || len(tools) != 0 {
		t.Fatalf("got %v, %v", tools, err)
	}
}

func TestConnectFailsTheTestWhenConnectingFails(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tb := &fakeTB{TB: t, ctx: ctx}
	done := make(chan struct{})

	go func() {
		defer close(done)
		fastmcptest.Connect(tb, fastmcp.New("notes"))
	}()
	<-done

	if want := "fastmcptest: connecting to the server: context canceled"; tb.fatal != want {
		t.Fatalf("got %q, want %q", tb.fatal, want)
	}
}
