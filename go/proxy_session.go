package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// proxyClientName is the name the proxy's client reports to its backend.
const proxyClientName = "fastmcp-go-proxy"

// A backendSession is one connection from a proxy to its backend, and the
// front requests it is forwarding now.
//
// A log message from the backend names no request, so it goes to the
// latest front request. A connection made for one front request has only
// that one, so its messages always reach the right client. Progress names
// the token the proxy sent, so it goes to the request that token belongs
// to on any connection.
type backendSession struct {
	cs     *mcp.ClientSession
	tokens atomic.Int64

	mu     sync.Mutex
	fronts []*frontCall
	// kill ends the connection at once, such as by killing its program;
	// killed records that it was asked to, in case it was asked before
	// the transport set kill.
	kill   func()
	killed bool
}

// A frontCall is one front request a backend session is forwarding.
type frontCall struct {
	ctx context.Context
	// token is the progress token the proxy sent the backend for this
	// request, or "" when the client asked for no progress.
	token string
}

// connectBackend connects to target for the front request in ctx.
func connectBackend(ctx context.Context, target ProxyTarget) (*backendSession, error) {
	b := &backendSession{}
	if err := b.connect(ctx, target, nil); err != nil {
		return nil, err
	}
	return b, nil
}

// connect connects b to target for the front request in ctx. When
// changed is not nil, the connection listens for the backend's list
// changes and calls changed with each notification's method.
func (b *backendSession) connect(ctx context.Context, target ProxyTarget, changed func(method string)) error {
	opts := &mcp.ClientOptions{
		// Each request declares the front client's capabilities in its
		// _meta (proxyMeta), so the connection declares none of its own.
		Capabilities:                &mcp.ClientCapabilities{},
		LoggingMessageHandler:       b.logged, //nolint:staticcheck // SA1019: 2026-07-28 deprecates logging, but servers still send log messages
		ProgressNotificationHandler: b.progressed,
		// A request for input goes to the front client, which answers it.
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	}
	if changed != nil {
		// go-sdk listens on subscriptions/listen for each kind that has
		// a handler and that the backend says it announces.
		opts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) { changed("notifications/tools/list_changed") }
		opts.ResourceListChangedHandler = func(context.Context, *mcp.ResourceListChangedRequest) {
			changed("notifications/resources/list_changed")
		}
		opts.PromptListChangedHandler = func(context.Context, *mcp.PromptListChangedRequest) { changed("notifications/prompts/list_changed") }
	}
	c := mcp.NewClient(&mcp.Implementation{Name: proxyClientName, Version: Version()}, opts)
	// The client sends skills/list only when it is registered.
	must.OK(mcp.AddSendingCustomMethod[*skills.ListParams, *skills.ListResult](c, "skills/list"))
	cs, err := c.Connect(ctx, target.open(ctx, b), &mcp.ClientSessionOptions{ProtocolVersion: protocolVersion})
	if err != nil {
		return fmt.Errorf("fastmcp: connecting to the proxy's backend: %w", err)
	}
	// go-sdk falls back to the initialize handshake of 2025-11-25 when
	// server/discover fails, and no option turns that off.
	if got := cs.InitializeResult().ProtocolVersion; got != protocolVersion {
		err := fmt.Errorf("fastmcp: the proxy's backend negotiated protocol version %s, and the proxy speaks only %s", got, protocolVersion)
		return errors.Join(err, cs.Close())
	}
	b.cs = cs
	return nil
}

// onKill sets how terminate ends the connection, and ends it now when
// terminate has already been called.
func (b *backendSession) onKill(kill func()) {
	b.mu.Lock()
	killed := b.killed
	b.kill = kill
	b.mu.Unlock()
	if killed {
		kill()
	}
}

// terminate ends the connection at once, without waiting for the backend.
func (b *backendSession) terminate() {
	b.mu.Lock()
	b.killed = true
	kill := b.kill
	b.mu.Unlock()
	if kill != nil {
		kill()
	}
}

// enter records the front request in ctx as one the session is
// forwarding, with a progress token of its own when the client asked for
// progress.
func (b *backendSession) enter(ctx context.Context) *frontCall {
	f := &frontCall{ctx: ctx}
	if _, asked := RequestMeta(ctx)["progressToken"]; asked {
		f.token = "fastmcp-proxy-" + strconv.FormatInt(b.tokens.Add(1), 10)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fronts = append(b.fronts, f)
	return f
}

// leave forgets f, so nothing more is sent to its client.
func (b *backendSession) leave(f *frontCall) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fronts = slices.DeleteFunc(b.fronts, func(g *frontCall) bool { return g == f })
}

// latest returns the front request that started last, or nil.
func (b *backendSession) latest() *frontCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.fronts) == 0 {
		return nil
	}
	return b.fronts[len(b.fronts)-1]
}

// withToken returns the front request whose progress token is token.
func (b *backendSession) withToken(token any) *frontCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, f := range b.fronts {
		if f.token != "" && f.token == token {
			return f
		}
	}
	return nil
}

func (b *backendSession) logged(_ context.Context, req *mcp.LoggingMessageRequest) {
	b.forwardLog(req.Params)
}

func (b *backendSession) progressed(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
	b.forwardProgress(req.Params)
}

// forwardLog sends a backend's log message to the latest front request's
// client as the backend sent it, at the level that client asked for.
func (b *backendSession) forwardLog(params *mcp.LoggingMessageParams) { //nolint:staticcheck // SA1019: see connectBackend
	f := b.latest()
	if f == nil {
		return
	}
	if ss, ok := Session(f.ctx); ok {
		// A message that fails to send does not fail the request, as a
		// handler's own log messages do not.
		_ = ss.Log(f.ctx, params) //nolint:staticcheck // SA1019: see connectBackend
		return
	}
	r, ok := requestFrom(f.ctx)
	if !ok {
		return
	}
	// A detached request logs through its sink, which takes slog records.
	h := r.src.logHandler(f.ctx, params.Logger)
	if h == nil {
		return
	}
	level := mcpLogLevels[params.Level]
	if h.Enabled(f.ctx, level) {
		_ = h.Handle(f.ctx, slog.NewRecord(time.Now(), level, logText(params.Data), 0))
	}
}

// mcpLogLevels maps the protocol's log levels to slog's, as go-sdk's
// logging handler maps them the other way.
var mcpLogLevels = map[mcp.LoggingLevel]slog.Level{ //nolint:staticcheck // SA1019: see connectBackend
	"debug":     mcp.LevelDebug,
	"info":      mcp.LevelInfo,
	"notice":    mcp.LevelNotice,
	"warning":   mcp.LevelWarning,
	"error":     mcp.LevelError,
	"critical":  mcp.LevelCritical,
	"alert":     mcp.LevelAlert,
	"emergency": mcp.LevelEmergency,
}

// logText returns the message of a log message's data: the "msg" of the
// object a FastMCP server sends, or else the data itself, as text or JSON,
// as Python FastMCP's proxy forwards it.
func logText(data any) string {
	if m, ok := data.(map[string]any); ok {
		if msg, ok := m["msg"].(string); ok {
			return msg
		}
	}
	if s, ok := data.(string); ok {
		return s
	}
	text, _ := json.Marshal(data)
	return string(text)
}

// forwardProgress sends a backend's progress to the front request whose
// token it carries.
func (b *backendSession) forwardProgress(params *mcp.ProgressNotificationParams) {
	if f := b.withToken(params.ProgressToken); f != nil {
		Progress(f.ctx, params.Progress, params.Total, params.Message)
	}
}

// go-sdk hands notifications to their handlers on a goroutine of their
// own, so one sent just before a response can reach its handler after
// the call has returned. A connection made for one request waits for
// them when it closes (ProxyProvider.do). A shared connection never
// closes between requests, so notifyingConn reads log messages and
// progress below go-sdk and forwards each before the reader takes the
// next message: one sent before a response is forwarded before the call
// returns. go-sdk's connection for a command keeps no session state, so
// wrapping it loses nothing.
type notifyingConn struct {
	mcp.Connection
	session *backendSession
}

// Read returns the next message that is not a log message or progress,
// which it forwards instead.
func (c notifyingConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := c.Connection.Read(ctx)
		if err != nil {
			return nil, err
		}
		req, ok := msg.(*jsonrpc.Request)
		if !ok || req.IsCall() || !c.session.forwardRaw(req.Method, req.Params) {
			return msg, nil
		}
	}
}

// forwardRaw forwards a log message or progress notification, and reports
// whether method is one of them.
func (b *backendSession) forwardRaw(method string, raw json.RawMessage) bool {
	switch method {
	case "notifications/message":
		var params mcp.LoggingMessageParams //nolint:staticcheck // SA1019: see connectBackend
		if json.Unmarshal(raw, &params) == nil {
			b.forwardLog(&params)
		}
		return true
	case "notifications/progress":
		var params mcp.ProgressNotificationParams
		if json.Unmarshal(raw, &params) == nil {
			b.forwardProgress(&params)
		}
		return true
	}
	return false
}
