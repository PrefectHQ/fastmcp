package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// stuckTarget is a shared target whose backend connects and never
// answers, as a hung program does. Each connection sends itself on
// started, and killing it ends it.
func stuckTarget(started chan<- *stuckConn, timeout time.Duration) ProxyTarget {
	return ProxyTarget{shared: true, startTimeout: timeout, open: func(_ context.Context, b *backendSession) mcp.Transport {
		return stuckTransport{session: b, started: started}
	}}
}

type stuckTransport struct {
	session *backendSession
	started chan<- *stuckConn
}

func (t stuckTransport) Connect(context.Context) (mcp.Connection, error) {
	c := &stuckConn{closed: make(chan struct{})}
	t.session.onKill(c.end)
	t.started <- c
	return c, nil
}

type stuckConn struct {
	once   sync.Once
	closed chan struct{}
}

func (c *stuckConn) end() { c.once.Do(func() { close(c.closed) }) }

func (c *stuckConn) Read(context.Context) (jsonrpc.Message, error) {
	<-c.closed
	return nil, io.EOF
}

func (*stuckConn) Write(context.Context, jsonrpc.Message) error { return nil }

func (c *stuckConn) Close() error {
	c.end()
	return nil
}

func (*stuckConn) SessionID() string { return "" }

func TestARequestThatGivesUpOnAStartLeavesItToTheOthers(t *testing.T) {
	t.Parallel()
	started := make(chan *stuckConn, 1)
	p := NewProxyProvider(stuckTarget(started, 0))
	first, cancelFirst := context.WithCancel(t.Context())
	second, cancelSecond := context.WithCancel(t.Context())
	firstDone, secondDone := make(chan error), make(chan error)
	go func() { _, err := p.ListTools(first); firstDone <- err }()
	conn := <-started
	go func() { _, err := p.ListTools(second); secondDone <- err }()

	cancelSecond()
	secondErr := <-secondDone
	p.mu.Lock()
	stillStarting := p.starting != nil
	p.mu.Unlock()
	cancelFirst()
	firstErr := <-firstDone
	<-conn.closed

	if !errors.Is(secondErr, context.Canceled) || !stillStarting || !errors.Is(firstErr, context.Canceled) {
		t.Fatalf("got %v, %v, and still starting %v", secondErr, firstErr, stillStarting)
	}
}

func TestAProgramThatDoesNotStartInTimeIsKilled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan *stuckConn, 1)
		p := NewProxyProvider(stuckTarget(started, time.Second))
		begin := time.Now()
		_, err := p.ListTools(t.Context())
		conn := <-started
		<-conn.closed
		if err == nil || !strings.Contains(err.Error(), "did not start within 1s") || time.Since(begin) != time.Second {
			t.Fatalf("got %v after %v", err, time.Since(begin))
		}
	})
}

func TestStopKillsAProgramThatIsStarting(t *testing.T) {
	t.Parallel()
	started := make(chan *stuckConn, 1)
	p := NewProxyProvider(stuckTarget(started, 0))
	listed := make(chan error)
	go func() { _, err := p.ListTools(t.Context()); listed <- err }()
	conn := <-started

	stopErr := p.Stop(t.Context())
	listErr := <-listed
	<-conn.closed
	_, stoppedErr := p.ListTools(t.Context())

	if stopErr != nil || !errors.Is(listErr, context.Canceled) || !errors.Is(stoppedErr, errProxyStopped) {
		t.Fatalf("got %v, %v, and %v", stopErr, listErr, stoppedErr)
	}
}

// failingTarget is a shared target whose connections all fail, and
// which counts them in attempts.
func failingTarget(attempts *atomic.Int32) ProxyTarget {
	return ProxyTarget{shared: true, open: func(context.Context, *backendSession) mcp.Transport {
		attempts.Add(1)
		return failingTransport{}
	}}
}

type failingTransport struct{}

func (failingTransport) Connect(context.Context) (mcp.Connection, error) {
	return nil, errors.New("no such program")
}

// A restart attempt is one request's work: the requests that arrive while
// the program waits to start again fail at once, without a start.
func TestARequestDuringTheRestartDelayFailsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		p := NewProxyProvider(failingTarget(&attempts))
		begin := time.Now()
		var got []string
		for _, wait := range []time.Duration{0, 0, 0, 100 * time.Millisecond, 0} {
			time.Sleep(wait)
			_, err := p.ListTools(t.Context())
			got = append(got, fmt.Sprintf("%d %v", attempts.Load(), err))
		}
		const failed = "fastmcp: connecting to the proxy's backend: no such program"
		want := []string{
			"1 " + failed,
			"2 " + failed,
			"2 fastmcp: the proxy's backend failed to start; the proxy starts it again in 100ms",
			"3 " + failed,
			"3 fastmcp: the proxy's backend failed to start; the proxy starts it again in 200ms",
		}
		if !slices.Equal(got, want) || time.Since(begin) != 100*time.Millisecond {
			t.Fatalf("got %q after %v", got, time.Since(begin))
		}
	})
}

// Shutdown stops a start that a request waits on when it begins, so the
// request returns and Shutdown need not wait out its deadline.
func TestShutdownDoesNotWaitForAProgramThatNeverStarts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan *stuckConn, 1)
		front := New("front")
		front.AddProvider(NewProxyProvider(stuckTarget(started, 0)))
		if err := front.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		cs := connectInternal(t, front, nil)
		go func() { _, _ = cs.ListTools(t.Context(), nil) }()
		conn := <-started

		begin := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		err := front.Shutdown(ctx)
		<-conn.closed

		if err != nil || time.Since(begin) != 0 {
			t.Fatalf("got %v after %v", err, time.Since(begin))
		}
	})
}

func TestRestartDelay(t *testing.T) {
	t.Parallel()
	cases := map[int]time.Duration{
		0:   0,
		1:   0,
		2:   100 * time.Millisecond,
		3:   200 * time.Millisecond,
		10:  25600 * time.Millisecond,
		11:  30 * time.Second,
		100: 30 * time.Second,
	}
	for failures, want := range cases {
		if got := restartDelay(failures); got != want {
			t.Errorf("restartDelay(%d) = %v, want %v", failures, got, want)
		}
	}
}

// slowClosingTarget is a shared target that reaches s, whose connections
// close only once they are killed.
func slowClosingTarget(s *Server) ProxyTarget {
	return ProxyTarget{shared: true, open: func(_ context.Context, b *backendSession) mcp.Transport {
		return slowClosingTransport{inner: s.InMemory(), session: b}
	}}
}

type slowClosingTransport struct {
	inner   mcp.Transport
	session *backendSession
}

func (t slowClosingTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	killed := make(chan struct{})
	var once sync.Once
	t.session.onKill(func() { once.Do(func() { close(killed) }) })
	return slowClosingConn{Connection: conn, killed: killed}, nil
}

type slowClosingConn struct {
	mcp.Connection
	killed chan struct{}
}

func (c slowClosingConn) Close() error {
	<-c.killed
	return c.Connection.Close()
}

func TestStopKillsAProgramThatDoesNotExitBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	p := NewProxyProvider(slowClosingTarget(New("backend")))
	if _, err := p.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.Stop(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestAStartedProviderStartsItsProgramAgainAfterStop(t *testing.T) {
	t.Parallel()
	p := NewProxyProvider(slowClosingTarget(New("backend")))
	t.Cleanup(func() {
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		_ = p.Stop(ended)
	})
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Discovery waits a few seconds for a program that is starting, then
// answers without its instructions and leaves the start running for the
// requests that follow.
func TestDiscoveryDoesNotWaitLongForAProgramThatIsStarting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan *stuckConn, 1)
		p := NewProxyProvider(stuckTarget(started, 0))
		front := New("front")
		front.AddProvider(p)
		front.AddMiddleware(proxyInstructions{provider: p})

		begin := time.Now()
		cs := connectInternal(t, front, nil)
		waited := time.Since(begin)
		conn := <-started
		p.mu.Lock()
		stillStarting := p.starting != nil
		p.mu.Unlock()
		_ = p.Stop(t.Context())
		<-conn.closed

		if waited != proxyDiscoverWait || cs.InitializeResult().Instructions != "" || !stillStarting {
			t.Fatalf("waited %v for %q; still starting %v", waited, cs.InitializeResult().Instructions, stillStarting)
		}
	})
}
