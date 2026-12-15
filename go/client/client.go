// Package client connects to an MCP server that speaks protocol version
// 2026-07-28.
//
// Connect takes an [mcp.Transport]: a server's InMemory method, [HTTP], or
// [Command]. Results and handler arguments are go-sdk types, so the mcp
// package is part of this package's API.
package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/skills"
)

// protocolVersion is the one MCP protocol version this client speaks.
const protocolVersion = "2026-07-28"

// ErrUnsupportedProtocol is returned by [Connect] when the server does not
// speak protocol version 2026-07-28.
var ErrUnsupportedProtocol = errors.New("unsupported MCP protocol version")

// A Client is a connection to one MCP server. Its methods are safe to call
// from more than one goroutine.
type Client struct {
	sdk     *mcp.Client
	session *mcp.ClientSession
	// tapped says whether the client reads raw messages below the SDK; see
	// raw.go.
	tapped bool
	// elicit is the SDK's form of the [WithElicitationHandler] handler,
	// or nil.
	elicit func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error)
	listen *listenWatch
	// timeout is the [WithTimeout] limit, or zero.
	timeout time.Duration
	// events says whether the client declared the events extension; see
	// [WithEventsExtension].
	events bool
	// logger receives the warnings of event subscriptions.
	logger *slog.Logger
	// paramHeaders holds, by event name, the arguments the last
	// [Client.ListEvents] found to travel in Mcp-Param headers.
	eventsMu     sync.Mutex
	paramHeaders map[string][]paramHeader
	// life is what Close ends before it closes the session.
	life *lifetime
}

// An Option configures a [Client].
type Option func(*settings)

// settings is what the options collect before [Connect] builds the SDK
// client. The SDK's own options cannot hold the roots, extensions, and
// middleware, which Connect adds to the client after creating it.
type settings struct {
	sdk        mcp.ClientOptions
	roots      []*mcp.Root //nolint:staticcheck // SA1019: see roots.go
	hasRoots   bool
	extensions []Extension
	middleware []mcp.Middleware
	// err is the first invalid option's error.
	err error
	// timeout bounds each response; see [WithTimeout].
	timeout time.Duration
	// listenEnded is the [WithListenEnded] handler, or nil.
	listenEnded func(context.Context, *mcp.SubscriptionsListenParams, error)
	// tapped is set by Connect when the transport is tapped.
	tapped bool
	// events is set by [WithEventsExtension].
	events bool
}

// WithElicitationHandler sets the handler that answers a server's requests
// for input, including the input requests of a tool call, prompt, or
// resource read and of a background task, as Python FastMCP's
// elicitation_handler does. message is what the server asks, and params
// the whole request: a form request's schema, or a URL request's URL. The
// client advertises the elicitation capability, in form and URL modes,
// only when this option is given. The client calls the handler from
// several goroutines at once when a server sends several input requests,
// or when calls run in parallel, so a handler that asks a single user must
// serialize itself.
func WithElicitationHandler(h func(ctx context.Context, message string, params *mcp.ElicitParams) (*mcp.ElicitResult, error)) Option {
	return func(s *settings) {
		s.sdk.ElicitationHandler = func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return h(ctx, req.Params.Message, req.Params)
		}
	}
}

// WithProgressHandler sets the handler for progress notifications, as
// Python FastMCP's progress_handler does. total is 0 when the server does
// not know it, and message is "" when it sends none. With it, the client
// sends a progress token with every tool call, prompt, and resource read.
func WithProgressHandler(h func(ctx context.Context, progress, total float64, message string)) Option {
	return func(s *settings) {
		s.sdk.ProgressNotificationHandler = func(ctx context.Context, req *mcp.ProgressNotificationClientRequest) {
			h(ctx, req.Params.Progress, req.Params.Total, req.Params.Message)
		}
	}
}

// WithLogHandler sets the handler for log messages, as Python FastMCP's
// log_handler does. With it, the client asks for messages at every level
// on each request.
func WithLogHandler(h func(ctx context.Context, message *mcp.LoggingMessageParams)) Option { //nolint:staticcheck // SA1019: see below
	// 2026-07-28 deprecates logging, but servers still send log messages
	// to clients that ask for them.
	return func(s *settings) {
		s.sdk.LoggingMessageHandler = func(ctx context.Context, req *mcp.LoggingMessageRequest) { //nolint:staticcheck // SA1019: see above
			h(ctx, req.Params)
		}
	}
}

// Connect connects to the server at target and negotiates protocol version
// 2026-07-28. The client declares the io.modelcontextprotocol/skills
// extension, the capability of each handler option it is given, and the
// extensions of any [WithExtension]. ctx bounds connecting only; the
// connection lasts until [Client.Close].
//
// When the server negotiates any other version, Connect closes the
// connection and returns an error that wraps [ErrUnsupportedProtocol].
func Connect(ctx context.Context, target mcp.Transport, opts ...Option) (*Client, error) {
	var set settings
	for _, opt := range opts {
		opt(&set)
	}
	if set.err != nil {
		return nil, set.err
	}
	if set.sdk.CreateMessageHandler != nil && set.sdk.CreateMessageWithToolsHandler != nil { //nolint:staticcheck // SA1019: see sampling.go
		return nil, errors.New("client: set only one of the sampling handlers, CreateMessageHandler and CreateMessageWithToolsHandler")
	}
	target, set.tapped = tapTransport(target)
	set.sdk.Capabilities = set.capabilities()

	sdk := mcp.NewClient(&mcp.Implementation{Name: "fastmcp-go", Version: fastmcp.Version()}, &set.sdk)
	addSkillMethods(sdk)
	addTaskMethods(sdk)
	addEventMethods(sdk)
	sdk.AddRoots(set.roots...) //nolint:staticcheck // SA1019: see roots.go
	for _, e := range set.extensions {
		e.Register(sdk)
	}
	if set.sdk.LoggingMessageHandler != nil { //nolint:staticcheck // SA1019: see WithLogHandler
		sdk.AddSendingMiddleware(requestLogs)
	}
	if set.sdk.ProgressNotificationHandler != nil {
		sdk.AddSendingMiddleware(requestProgress())
	}
	// The SDK opens the list-changed stream while it connects, so the
	// watch is in place before that.
	listen := newListenWatch(set.listenEnded)
	sdk.AddSendingMiddleware(listen.middleware)
	if set.timeout > 0 {
		sdk.AddSendingMiddleware(timeoutMiddleware(set.timeout, set.tapped))
		if !set.tapped {
			sdk.AddReceivingMiddleware(pauseForInput)
		}
	}
	sdk.AddSendingMiddleware(set.middleware...)

	cs, err := sdk.Connect(ctx, target, &mcp.ClientSessionOptions{ProtocolVersion: protocolVersion})
	if err != nil {
		listen.stop()
		return nil, err
	}
	// The SDK falls back to the initialize handshake of 2025-11-25 when
	// server/discover fails, and no option turns that off.
	if got := cs.InitializeResult().ProtocolVersion; got != protocolVersion {
		listen.stop()
		err := fmt.Errorf("%w: the server negotiated %s, and this client speaks only %s", ErrUnsupportedProtocol, got, protocolVersion)
		return nil, errors.Join(err, cs.Close())
	}
	return &Client{
		sdk: sdk, session: cs, tapped: set.tapped, elicit: set.sdk.ElicitationHandler, listen: listen, timeout: set.timeout,
		events: set.events && set.tapped, logger: cmp.Or(set.sdk.Logger, slog.Default()), life: newLifetime(),
	}, nil
}

// capabilities returns the capabilities the client declares: those
// [WithCapabilities] set, or none, plus the roots capability when there are
// roots, the skills extension, whose methods every Client can call, and
// the extension of each [Extension]. The SDK adds sampling and elicitation
// itself when there is a handler for them. A handler option never replaces
// a capability the caller's value sets. It copies the caller's value, so
// that is not changed.
func (s *settings) capabilities() *mcp.ClientCapabilities {
	// Without an explicit value the SDK advertises roots, which this client
	// does not serve unless it has roots.
	declared := &mcp.ClientCapabilities{}
	if s.sdk.Capabilities != nil {
		*declared = *s.sdk.Capabilities
	}
	// Handler options fill in only what the caller's capabilities leave
	// unset. The SDK does the same for sampling and elicitation, except
	// for sampling's tools, which this fills in.
	if s.hasRoots && declared.RootsV2 == nil { //nolint:staticcheck // SA1019: see roots.go
		declared.RootsV2 = &mcp.RootCapabilities{} //nolint:staticcheck // SA1019: see roots.go
	}
	if s.sdk.CreateMessageWithToolsHandler != nil && declared.Sampling != nil && declared.Sampling.Tools == nil { //nolint:staticcheck // SA1019: see sampling.go
		sampling := *declared.Sampling                    //nolint:staticcheck // SA1019: see sampling.go
		sampling.Tools = &mcp.SamplingToolsCapabilities{} //nolint:staticcheck // SA1019: see sampling.go
		declared.Sampling = &sampling                     //nolint:staticcheck // SA1019: see sampling.go
	}
	if s.sdk.ElicitationHandler != nil && declared.Elicitation == nil {
		// As Python's SDK does, a handler declares both modes; go-sdk
		// declares only form mode.
		declared.Elicitation = &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{}}
	}
	declared.Extensions = maps.Clone(declared.Extensions)
	declared.AddExtension(skills.ExtensionID, nil)
	if s.tapped {
		// The client can follow a task and a push subscription only when
		// it reads the raw messages of the transport. As in Python
		// FastMCP, tasks are declared on every client and events only on
		// request.
		declared.AddExtension(tasksExtensionID, nil)
		if s.events {
			declared.AddExtension(eventsExtensionID, nil)
		}
	}
	for _, e := range s.extensions {
		declared.AddExtension(e.Identifier(), e.Settings())
	}
	return declared
}

// requestLogs adds the lowest log level to every message the client sends,
// because in 2026-07-28 a server sends log messages for a request only when
// the request names a level.
func requestLogs(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		setMeta(req.GetParams(), mcp.MetaKeyLogLevel, "debug") //nolint:staticcheck // SA1019: see WithLogHandler
		return next(ctx, method, req)
	}
}

// progressMethods are the requests whose handlers can report progress.
var progressMethods = map[string]bool{
	"tools/call":     true,
	"prompts/get":    true,
	"resources/read": true,
}

// requestProgress adds a progress token, unique within the client, to each
// request in progressMethods. A server sends progress only for a request
// that carries a token.
func requestProgress() mcp.Middleware {
	var tokens atomic.Int64
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if progressMethods[method] {
				setMeta(req.GetParams(), "progressToken", tokens.Add(1))
			}
			return next(ctx, method, req)
		}
	}
}

// setMeta sets one _meta key on params. It copies the map, because the
// caller's params may share it.
func setMeta(params mcp.Params, key string, value any) {
	m := mcp.Meta{}
	maps.Copy(m, params.GetMeta())
	m[key] = value
	params.SetMeta(m)
}

// Command returns a transport that starts the named program and speaks to
// it over its standard input and output. The program's standard error goes
// to this process's standard error, so a server that fails on start can
// say why. Closing the client stops the program.
//
// The program inherits this process's environment and working directory.
func Command(name string, args ...string) mcp.Transport {
	// The program outlives Connect's context, so it gets none.
	cmd := exec.Command(name, args...) //nolint:gosec,noctx // G204: the caller chooses the program; see above
	cmd.Stderr = os.Stderr
	return &mcp.CommandTransport{Command: cmd}
}

// Close ends the connection. It first ends the event subscriptions the
// client holds and the task polls it is running, which then report an
// error that wraps [mcp.ErrConnectionClosed], because the connection
// cannot close while their requests are in flight.
func (c *Client) Close() error {
	c.endWork()
	c.listen.stop()
	return c.session.Close()
}

// ProtocolVersion returns the negotiated protocol version, which is always
// 2026-07-28.
func (c *Client) ProtocolVersion() string { return c.session.InitializeResult().ProtocolVersion }

// Instructions returns the instructions the server sent, or "" when it sent
// none.
func (c *Client) Instructions() string { return c.session.InitializeResult().Instructions }

// Capabilities returns the capabilities the server declared, such as
// whether it has tools and which extensions it serves.
func (c *Client) Capabilities() *mcp.ServerCapabilities {
	return c.session.InitializeResult().Capabilities
}

// ServerInfo returns the name and version the server reported.
func (c *Client) ServerInfo() *mcp.Implementation { return c.session.InitializeResult().ServerInfo }

// Session returns the SDK session, for anything this package does not wrap.
func (c *Client) Session() *mcp.ClientSession { return c.session }

// ListTools returns every tool the server lists, across all pages.
func (c *Client) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	return collect(c.session.Tools(ctx, nil))
}

// ListResources returns every fixed resource the server lists, across all
// pages.
func (c *Client) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	return collect(c.session.Resources(ctx, nil))
}

// ListResourceTemplates returns every resource template the server lists,
// across all pages.
func (c *Client) ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	return collect(c.session.ResourceTemplates(ctx, nil))
}

// ListPrompts returns every prompt the server lists, across all pages.
func (c *Client) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	return collect(c.session.Prompts(ctx, nil))
}

// ReadResource reads the resource at uri. When the server asks for input,
// the client answers with the [WithElicitationHandler] handler and retries.
func (c *Client) ReadResource(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	return c.session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
}

// GetPrompt renders the named prompt with args. When the server asks for
// input, the client answers with the [WithElicitationHandler] handler and retries.
func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (*mcp.GetPromptResult, error) {
	return c.session.GetPrompt(ctx, &mcp.GetPromptParams{Name: name, Arguments: args})
}

// collect drains a paginated SDK iterator, stopping at the first error.
func collect[T any](seq iter.Seq2[*T, error]) ([]*T, error) {
	var all []*T
	for v, err := range seq {
		if err != nil {
			return nil, err
		}
		all = append(all, v)
	}
	return all, nil
}
