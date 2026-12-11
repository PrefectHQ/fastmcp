package events

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// ExtensionID is the identifier of the events extension (SEP-3415).
const ExtensionID = "io.modelcontextprotocol/events"

// The error codes SEP-3415 allocates. A reader that returns a
// *jsonrpc.Error with CodeNotFound, CodeForbidden, or CodeUnsupported ends
// the stream or webhook subscription that reads it.
const (
	// CodeNotFound: the event type, or the webhook subscription, does not
	// exist.
	CodeNotFound = -32023
	// CodeForbidden: the client may not subscribe.
	CodeForbidden = -32024
	// CodeResourceExhausted: the client holds too many subscriptions, or
	// asked for too many verifications.
	CodeResourceExhausted = -32025
	// CodeUnsupported: the server does not offer what was asked, such as
	// push delivery.
	CodeUnsupported = -32026
	// CodeCallbackEndpointError: a webhook's callback URL could not be
	// verified.
	CodeCallbackEndpointError = -32027
)

// DefaultPollInterval is how long clients wait between polls, and how
// often a stream reads an event type that has a reader, unless
// [WithPollInterval] sets another.
const DefaultPollInterval = 30 * time.Second

// An Extension serves the events extension (SEP-3415), as Python
// FastMCP's EventsExtension does: event types a client lists with
// events/list, reads with events/poll, and subscribes to with
// events/stream, which holds the request open and pushes each event as it
// arrives, or by webhook with events/subscribe when [WithWebhooks] is set.
// Register it with [fastmcp.WithExtension], and declare its event types
// with [Define] and [DefineFiltered].
//
// Events come from a reader that reads an upstream's history from a
// cursor (see [Type.SetReader]), or are recorded in the extension's
// [Log] by [Type.Emit], directly or from a source the extension runs (see
// [Extension.Source]). events/poll answers each request on its own, so the
// server keeps no subscription state for it.
//
// The server's Start runs the sources and the webhook sender; its
// Shutdown ends every open stream (see [fastmcp.Stopping]) and then stops
// them.
type Extension struct {
	fastmcp.BaseExtension

	pollInterval time.Duration
	push         bool
	log          Log
	runSources   bool
	webhooks     *Webhooks
	logger       *slog.Logger
	// streamsPerCaller and maxStreams cap open streams; zero or less
	// means no cap.
	streamsPerCaller int
	maxStreams       int

	mu      sync.Mutex
	types   map[string]*registration
	sources []namedSource
	// streams counts the open streams, in total under "" and per caller
	// under the caller's principal.
	streams map[string]int
	// stop ends what Start started, and running counts it.
	stop    context.CancelFunc
	running sync.WaitGroup
}

// An Option configures an [Extension].
type Option func(*Extension)

// WithPollInterval sets how long clients wait between polls, and how
// often a stream reads an event type that has a reader. The default is
// [DefaultPollInterval]. New panics when d is negative.
func WithPollInterval(d time.Duration) Option {
	return func(x *Extension) {
		if d < 0 {
			panic("events: the poll interval must not be negative")
		}
		x.pollInterval = d
	}
}

// WithoutPush stops the extension offering events/stream, for a host that
// cannot keep a response stream open.
func WithoutPush() Option { return func(x *Extension) { x.push = false } }

// WithLog keeps emitted events in log instead of the default
// [MemoryLog] of [DefaultBuffer] events per type, such as a log that
// replicas share.
func WithLog(log Log) Option { return func(x *Extension) { x.log = log } }

// WithoutSources stops the server running the sources in its lifespan,
// for a host that cannot run work between requests; another process runs
// them with [Extension.RunSources] against a shared log.
func WithoutSources() Option { return func(x *Extension) { x.runSources = false } }

// WithLogger sets the logger for failures that reach no client, such as a
// source that fails or a webhook that cannot be delivered. The default is
// [slog.Default].
func WithLogger(logger *slog.Logger) Option { return func(x *Extension) { x.logger = logger } }

// DefaultStreamsPerCaller and DefaultMaxStreams are the default caps on
// open streams, per authenticated caller and in total. Each open stream
// holds a goroutine and a connection, and a stream of a type with a
// reader calls the reader every poll interval, so the caps keep one
// caller, or many, from making the server hold or read without limit.
const (
	DefaultStreamsPerCaller = 100
	DefaultMaxStreams       = 10000
)

// WithStreamLimits caps the streams open at once: perCaller for each
// authenticated caller, keyed as webhook subscriptions are by the token's
// client ID, issuer, and subject, and total for the server. A stream past
// either cap is refused with [CodeResourceExhausted]. Zero or less means
// no cap. Callers without a token count only toward the total. The
// defaults are [DefaultStreamsPerCaller] and [DefaultMaxStreams].
func WithStreamLimits(perCaller, total int) Option {
	return func(x *Extension) { x.streamsPerCaller, x.maxStreams = perCaller, total }
}

// New returns an events extension configured by opts.
func New(opts ...Option) *Extension {
	x := &Extension{
		pollInterval:     DefaultPollInterval,
		push:             true,
		runSources:       true,
		streamsPerCaller: DefaultStreamsPerCaller,
		maxStreams:       DefaultMaxStreams,
		types:            map[string]*registration{},
		streams:          map[string]int{},
	}
	for _, o := range opts {
		o(x)
	}
	if x.log == nil {
		x.log = NewMemoryLog(DefaultBuffer)
	}
	if x.logger == nil {
		x.logger = slog.Default()
	}
	return x
}

// Identifier returns [ExtensionID].
func (x *Extension) Identifier() string { return ExtensionID }

// Log returns the log the extension keeps emitted events in.
func (x *Extension) Log() Log { return x.log }

// Methods returns events/list, events/poll, and events/stream, and
// events/subscribe and events/unsubscribe when webhooks are offered.
// events/stream answers -32026 when push is off.
func (x *Extension) Methods() []fastmcp.Method {
	methods := []fastmcp.Method{
		fastmcp.CustomMethod("events/list", x.list),
		fastmcp.CustomMethod("events/poll", x.poll),
		fastmcp.CustomMethod("events/stream", x.stream),
	}
	if x.webhooks != nil {
		methods = append(methods, x.webhooks.methods(x)...)
	}
	return methods
}

// add registers reg, or panics when its name is taken.
func (x *Extension) add(reg *registration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, taken := x.types[reg.name]; taken {
		panic(fmt.Sprintf("events: an event named %q is already registered", reg.name))
	}
	x.types[reg.name] = reg
}

// registration returns the event type named name, or nil.
func (x *Extension) registration(name string) *registration {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.types[name]
}

// registrations returns every event type, sorted by name.
func (x *Extension) registrations() []*registration {
	x.mu.Lock()
	defer x.mu.Unlock()
	regs := make([]*registration, 0, len(x.types))
	for _, r := range x.types {
		regs = append(regs, r)
	}
	slices.SortFunc(regs, func(a, b *registration) int { return cmp.Compare(a.name, b.name) })
	return regs
}

// emitted wakes the webhook sender after an emit.
func (x *Extension) emitted() {
	if x.webhooks != nil {
		x.webhooks.wake()
	}
}

// Start runs the sources, unless [WithoutSources] is set, and the webhook
// sender, unless it is off.
func (x *Extension) Start(context.Context) error {
	ctx, cancel := context.WithCancel(context.Background())
	x.mu.Lock()
	x.stop = cancel
	x.mu.Unlock()
	if x.runSources {
		x.startSources(ctx)
	}
	if x.webhooks != nil && x.webhooks.sender {
		x.goRun(func() { x.webhooks.run(ctx, x) })
	}
	return nil
}

// Stop stops the sources and the webhook sender, and waits for them to
// return, or for ctx to end.
func (x *Extension) Stop(ctx context.Context) error {
	x.mu.Lock()
	stop := x.stop
	x.stop = nil
	x.mu.Unlock()
	if stop != nil {
		stop()
	}
	done := make(chan struct{})
	go func() {
		x.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// goRun runs f on a goroutine that Stop waits for.
func (x *Extension) goRun(f func()) {
	x.running.Go(f)
}

// notFound is the -32023 error for an event type the server does not
// offer.
func notFound(name string) error {
	return &jsonrpc.Error{Code: CodeNotFound, Message: "Unknown event: " + name, Data: mustJSON(map[string]any{"kind": "event"})}
}

// openStream takes a place for a stream of the caller in ctx, and returns
// the function that gives it back, or a -32025 error when the caller or
// the server is at its cap.
func (x *Extension) openStream(ctx context.Context) (func(), error) {
	caller := ""
	if token, ok := fastmcp.AccessToken(ctx); ok {
		caller = principal(token)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.maxStreams > 0 && x.streams[""] >= x.maxStreams {
		return nil, &jsonrpc.Error{Code: CodeResourceExhausted, Message: "This server has as many event streams open as it allows"}
	}
	if caller != "" && x.streamsPerCaller > 0 && x.streams[caller] >= x.streamsPerCaller {
		return nil, &jsonrpc.Error{Code: CodeResourceExhausted, Message: "This client has as many event streams open as it allows"}
	}
	x.streams[""]++
	if caller != "" {
		x.streams[caller]++
	}
	return func() {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.release("")
		if caller != "" {
			x.release(caller)
		}
	}, nil
}

// release gives back one stream of key, and forgets a key with none.
func (x *Extension) release(key string) {
	x.streams[key]--
	if x.streams[key] == 0 {
		delete(x.streams, key)
	}
}
