// Package client connects to an MCP server that speaks protocol version
// 2026-07-28.
//
// Connect takes an [mcp.Transport]: a server's InMemory method, [HTTP], or
// [Command]. Results and handler arguments are go-sdk types, so the mcp
// package is part of this package's API.
package client

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// protocolVersion is the one MCP protocol version this client speaks.
const protocolVersion = "2026-07-28"

// ErrUnsupportedProtocol is returned by [Connect] when the server does not
// speak protocol version 2026-07-28.
var ErrUnsupportedProtocol = errors.New("unsupported MCP protocol version")

// A Client is a connection to one MCP server. Its methods are safe to call
// from more than one goroutine.
type Client struct {
	session *mcp.ClientSession
}

// An Option configures a [Client].
type Option func(*mcp.ClientOptions)

// WithElicitation sets the handler that answers a server's requests for
// input, including the input requests of a tool call, prompt, or resource
// read. The client advertises the elicitation capability only when this
// option is given.
func WithElicitation(h func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error)) Option {
	return func(o *mcp.ClientOptions) { o.ElicitationHandler = h }
}

// WithProgress sets the handler for progress notifications. With it, the
// client sends a progress token with every tool call, prompt, and resource
// read.
func WithProgress(h func(context.Context, *mcp.ProgressNotificationClientRequest)) Option {
	return func(o *mcp.ClientOptions) { o.ProgressNotificationHandler = h }
}

// WithLogging sets the handler for log messages. With it, the client asks
// for messages at every level on each request.
func WithLogging(h func(context.Context, *mcp.LoggingMessageRequest)) Option {
	// 2026-07-28 deprecates logging, but servers still send log messages
	// to clients that ask for them.
	return func(o *mcp.ClientOptions) { o.LoggingMessageHandler = h } //nolint:staticcheck // SA1019: see above
}

// Connect connects to the server at target and negotiates protocol version
// 2026-07-28. The client declares the io.modelcontextprotocol/skills
// extension, elicitation when [WithElicitation] is given, and any
// capabilities an option sets in [mcp.ClientOptions].Capabilities. ctx bounds connecting only; the connection lasts until
// [Client.Close].
//
// When the server negotiates any other version, Connect closes the
// connection and returns an error that wraps [ErrUnsupportedProtocol].
func Connect(ctx context.Context, target mcp.Transport, opts ...Option) (*Client, error) {
	var o mcp.ClientOptions
	for _, opt := range opts {
		opt(&o)
	}
	o.Capabilities = capabilities(o.Capabilities)

	sdk := mcp.NewClient(&mcp.Implementation{Name: "fastmcp-go", Version: fastmcp.Version()}, &o)
	addSkillMethods(sdk)
	if o.LoggingMessageHandler != nil { //nolint:staticcheck // SA1019: see WithLogging
		sdk.AddSendingMiddleware(requestLogs)
	}
	if o.ProgressNotificationHandler != nil {
		sdk.AddSendingMiddleware(requestProgress())
	}

	cs, err := sdk.Connect(ctx, target, &mcp.ClientSessionOptions{ProtocolVersion: protocolVersion})
	if err != nil {
		return nil, err
	}
	// The SDK falls back to the initialize handshake of 2025-11-25 when
	// server/discover fails, and no option turns that off.
	if got := cs.InitializeResult().ProtocolVersion; got != protocolVersion {
		err := fmt.Errorf("%w: the server negotiated %s, and this client speaks only %s", ErrUnsupportedProtocol, got, protocolVersion)
		return nil, errors.Join(err, cs.Close())
	}
	return &Client{session: cs}, nil
}

// capabilities returns the capabilities the client declares: those an
// option set, or none, plus the skills extension, whose methods every
// Client can call. The SDK adds elicitation itself when there is a handler
// for it. It copies caps, so the caller's value is not changed.
func capabilities(caps *mcp.ClientCapabilities) *mcp.ClientCapabilities {
	// Without an explicit value the SDK advertises roots, which this client
	// does not serve.
	declared := &mcp.ClientCapabilities{}
	if caps != nil {
		*declared = *caps
	}
	declared.Extensions = maps.Clone(declared.Extensions)
	declared.AddExtension(skills.ExtensionID, nil)
	return declared
}

// requestLogs adds the lowest log level to every message the client sends,
// because in 2026-07-28 a server sends log messages for a request only when
// the request names a level.
func requestLogs(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		setMeta(req.GetParams(), mcp.MetaKeyLogLevel, "debug") //nolint:staticcheck // SA1019: see WithLogging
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

// HTTP returns a transport that connects to a Streamable HTTP endpoint,
// such as "http://127.0.0.1:8000/mcp".
func HTTP(url string, opts ...HTTPOption) mcp.Transport {
	t := &mcp.StreamableClientTransport{Endpoint: url}
	for _, o := range opts {
		o(t)
	}
	return t
}

// An HTTPOption configures the transport [HTTP] returns.
type HTTPOption func(*mcp.StreamableClientTransport)

// WithHTTPClient sets the HTTP client that sends requests, for custom
// headers, TLS settings, or timeouts. The default is
// [http.DefaultClient].
func WithHTTPClient(c *http.Client) HTTPOption {
	return func(t *mcp.StreamableClientTransport) { t.HTTPClient = c }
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

// Close ends the connection.
func (c *Client) Close() error { return c.session.Close() }

// ProtocolVersion returns the negotiated protocol version, which is always
// 2026-07-28.
func (c *Client) ProtocolVersion() string { return c.session.InitializeResult().ProtocolVersion }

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
// the client answers with the [WithElicitation] handler and retries.
func (c *Client) ReadResource(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	return c.session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
}

// GetPrompt renders the named prompt with args. When the server asks for
// input, the client answers with the [WithElicitation] handler and retries.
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
