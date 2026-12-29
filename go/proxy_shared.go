package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// shared is the state of a shared target's connection, which
// ProxyProvider.mu guards.
type shared struct {
	// session is the connection, or nil when there is none.
	session *backendSession
	// starting is the start in progress, or nil.
	starting *startAttempt
	// stopped is set by Stop and cleared by Start, so that a request that
	// arrives during shutdown does not start a program nothing will stop.
	stopped bool
	// failures counts the starts and connections that failed since a
	// request last succeeded, and sets the delay before the next start.
	failures int
	// retryAt is when the next start may begin; until then requests that
	// need the connection fail at once.
	retryAt time.Time
	// fronts are the servers whose requests used the connection, which
	// hear of the backend's list changes.
	fronts map[*Server]struct{}
}

// A startAttempt is one start of a shared connection, which every request
// that needs the connection meanwhile waits for.
type startAttempt struct {
	done chan struct{}
	// cancel stops the start, killing what it has started.
	cancel context.CancelFunc
	// waiters counts the requests waiting; the last to give up cancels,
	// unless kept.
	waiters int
	// kept is set when discovery waited for the start, which then runs
	// on for the requests that follow even when no one waits.
	kept bool

	// b and err are the outcome, set before done is closed.
	b   *backendSession
	err error
}

// errProxyStopped is the error of a request that needs a shared
// connection after the provider stopped.
var errProxyStopped = errors.New("fastmcp: the proxy has stopped")

// Start lets the provider start its program again after [ProxyProvider.Stop].
func (p *ProxyProvider) Start(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = false
	return nil
}

// Stop ends the program of a [ProxyCommand] target. It kills a program
// that is still starting, closes the input of one that runs, and waits
// for it to exit; when ctx ends first, it kills the program.
func (p *ProxyProvider) Stop(ctx context.Context) error {
	p.mu.Lock()
	p.stopped = true
	// Cancelling under the lock decides the race with a start that has
	// just connected (startLocked): either it shared its connection
	// first, and b is that connection, or the cancel kills it.
	if p.starting != nil {
		p.starting.cancel()
		p.starting = nil
	}
	b := p.session
	p.session = nil
	p.mu.Unlock()
	if b == nil {
		return nil
	}
	return closeWithin(ctx, b)
}

// closeWithin closes b, and kills it when ctx ends first.
func closeWithin(ctx context.Context, b *backendSession) error {
	closed := make(chan error, 1)
	go func() { closed <- b.cs.Close() }()
	select {
	case err := <-closed:
		return err
	case <-ctx.Done():
		b.terminate()
		return fmt.Errorf("fastmcp: the proxy's backend did not stop in time and was killed: %w", errors.Join(ctx.Err(), <-closed))
	}
}

// do runs op on a connection to the backend for the front request in ctx:
// a new one that op's end closes, or the shared one.
func (p *ProxyProvider) do(ctx context.Context, op func(*backendSession, *frontCall) error) error {
	if p.target.shared {
		return p.doShared(ctx, op)
	}
	b, err := connectBackend(ctx, p.target)
	if err != nil {
		return err
	}
	f := b.enter(ctx)
	defer b.leave(f)
	err = op(b, f)
	// Close waits for the notifications that arrived before the response
	// to reach their handlers, which forward them while f is still the
	// connection's request. A failure to close does not change what the
	// backend answered.
	_ = b.cs.Close()
	return err
}

func (p *ProxyProvider) doShared(ctx context.Context, op func(*backendSession, *frontCall) error) error {
	b, err := p.sharedSession(ctx, false)
	if err != nil {
		return err
	}
	p.recordFront(ctx)
	f := b.enter(ctx)
	defer b.leave(f)
	err = op(b, f)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case err == nil:
		p.failures = 0
	case errors.Is(err, mcp.ErrConnectionClosed) && p.session == b:
		// The program ended; the next request starts it again.
		p.session = nil
		p.failedLocked()
	}
	return err
}

// failedLocked counts a failed start or connection, and sets when the
// next start may begin.
func (p *ProxyProvider) failedLocked() {
	p.failures++
	p.retryAt = time.Now().Add(restartDelay(p.failures))
}

// sharedSession returns the shared connection, starting it when there is
// none. Requests that need it while it starts wait for the same start,
// each until its own context ends or its server starts to shut down; the
// lock is not held while the program starts, so a program that never
// answers blocks no one else. A start that a request with keep began, or
// waited for, runs on when that request gives up.
//
// During the delay after failed starts, a request fails at once instead
// of waiting for the next start, so a program that cannot start makes
// each request fail quickly. A request looks up several components, and
// once the delay applies, its later lookups do not start the program
// again.
func (p *ProxyProvider) sharedSession(ctx context.Context, keep bool) (*backendSession, error) {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return nil, errProxyStopped
	}
	if b := p.session; b != nil {
		p.mu.Unlock()
		return b, nil
	}
	a := p.starting
	if a == nil {
		if wait := time.Until(p.retryAt); wait > 0 {
			p.mu.Unlock()
			return nil, fmt.Errorf("fastmcp: the proxy's backend failed to start; the proxy starts it again in %v", wait.Round(time.Millisecond))
		}
		a = p.startLocked(ctx)
	}
	a.waiters++
	a.kept = a.kept || keep
	p.mu.Unlock()
	select {
	case <-a.done:
		return a.b, a.err
	case <-ctx.Done():
		p.leave(a)
		return nil, ctx.Err()
	case <-Stopping(ctx):
		// Shutdown waits for this request before it stops the provider,
		// so the request leaves now, and the last to leave kills the
		// start.
		p.leave(a)
		return nil, errProxyStopped
	}
}

// leave ends a request's wait for a, and cancels a when no request is
// left waiting and none kept it.
func (p *ProxyProvider) leave(a *startAttempt) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a.waiters--
	if a.waiters == 0 && !a.kept && p.starting == a {
		// The next request starts afresh instead of joining a start that
		// is being killed.
		a.cancel()
		p.starting = nil
	}
}

// startLocked starts the shared connection for the front request in ctx.
// The start outlives ctx, which only the request's values reach.
func (p *ProxyProvider) startLocked(ctx context.Context) *startAttempt {
	attemptCtx, cancel := context.WithCancel(context.Background())
	a := &startAttempt{done: make(chan struct{}), cancel: cancel}
	p.starting = a
	go func() {
		defer close(a.done)
		defer cancel()
		a.b, a.err = p.startShared(attemptCtx, context.WithoutCancel(ctx), a)
	}()
	return a
}

// startShared connects to the target, killing what it started when
// attemptCtx ends or the target's start timeout passes. It shares the
// connection unless Stop or the waiters' leaving cancelled attemptCtx
// first.
func (p *ProxyProvider) startShared(attemptCtx, front context.Context, a *startAttempt) (*backendSession, error) {
	startCtx, cancel := context.WithCancel(attemptCtx)
	if p.target.startTimeout > 0 {
		startCtx, cancel = context.WithTimeout(attemptCtx, p.target.startTimeout)
	}
	defer cancel()
	b := &backendSession{}
	stop := context.AfterFunc(startCtx, b.terminate)
	err := b.connect(front, p.target, p.backendChanged)

	p.mu.Lock()
	// Stop and the last waiter cancel attemptCtx under the lock, so stop
	// reports whether they came first.
	live := stop()
	if p.starting == a {
		p.starting = nil
	}
	cancelled := attemptCtx.Err() != nil
	switch {
	case live && err == nil:
		p.session = b
	case !cancelled:
		// A failure to connect, or a timeout, delays the next start.
		p.failedLocked()
	}
	p.mu.Unlock()

	// When terminate ran, the connection is dead even if it connected,
	// and go-sdk closes it when its reader fails.
	if live {
		return b, err
	}
	if cancelled {
		return nil, attemptCtx.Err()
	}
	return nil, fmt.Errorf("fastmcp: the proxy's backend did not start within %v", p.target.startTimeout)
}

// Restart delays: none for the first restart, so a program that exits
// now and then comes back at once, then doubling from
// firstRestartDelay up to maxRestartDelay while starts keep failing.
const (
	firstRestartDelay = 100 * time.Millisecond
	maxRestartDelay   = 30 * time.Second
)

// restartDelay returns how long the proxy waits before it starts the
// program again after failures failed starts or connections.
func restartDelay(failures int) time.Duration {
	if failures < 2 {
		return 0
	}
	// 100ms doubled nine times passes the maximum, and a larger shift
	// would overflow.
	if failures-2 >= 9 {
		return maxRestartDelay
	}
	return min(firstRestartDelay<<(failures-2), maxRestartDelay)
}
