package fastmcp

import (
	"context"
	"errors"
	"maps"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// ErrNoRequest is the error from the functions that need a live request,
// [SendNotification], [ReadResource], [GetPrompt], and the list functions,
// when the context they get does not belong to one.
var ErrNoRequest = errors.New("fastmcp: the context is not in a request")

// The values [Transport] returns. Python FastMCP reports "stdio" and
// "streamable-http" and nothing for an in-memory client.
const (
	transportStdio    = "stdio"
	transportHTTP     = "streamable-http"
	transportInMemory = "memory"
)

type transportKey struct{}

// withTransport returns ctx marked as serving kind. The server marks the
// context it hands to the SDK, which every handler's context derives from.
func withTransport(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, transportKey{}, kind)
}

// taggedHTTP marks every request of h as arriving over HTTP, and warns on
// the first if the lifespan never started.
func (s *Server) taggedHTTP(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.warnUnlessStarted()
		h.ServeHTTP(w, r.WithContext(withHTTPVersion(withTransport(r.Context(), transportHTTP), r)))
	})
}

// Transport returns how the client of the request being handled reached
// the server: "stdio", "streamable-http", or "memory" for a client in the
// same process, as [Server.InMemory] connects one. It returns "" for a
// connection the server did not make, such as one a program makes by
// connecting [Server.MCP] to a transport of its own, and outside a
// request. A context from [Detach] has the transport of the context it was
// made from.
func Transport(ctx context.Context) string {
	kind, _ := ctx.Value(transportKey{}).(string)
	return kind
}

// RequestMeta returns a copy of the _meta of the request being handled, which
// carries the protocol version, the client's capabilities and info, the
// progress token, and anything else the client added. The copy is
// shallow: change a nested value and the request's changes too, so treat
// them as read-only. RequestMeta returns nil outside a request and when the
// request has no _meta.
func RequestMeta(ctx context.Context) map[string]any {
	r, ok := requestFrom(ctx)
	if !ok {
		return nil
	}
	return r.src.meta()
}

// ClientID returns the "client_id" the client put in the request's _meta,
// or "" when it put none, as Python FastMCP's client_id reads it. It is a
// label the client chooses and not an identity: the OAuth client a token
// was issued to is [VerifiedToken].ClientID, from [AccessToken].
func ClientID(ctx context.Context) string {
	id, _ := RequestMeta(ctx)["client_id"].(string)
	return id
}

// ProtocolVersion returns the MCP protocol version the request being
// handled was made with, which its _meta carries, or the version this
// server speaks when the _meta has none. It returns "" outside a request.
func ProtocolVersion(ctx context.Context) string {
	r, ok := requestFrom(ctx)
	if !ok {
		return ""
	}
	if version, ok := r.src.meta()[mcp.MetaKeyProtocolVersion].(string); ok {
		return version
	}
	return protocolVersion
}

// ClientExtension returns the settings the client declared for the MCP
// extension with the given identifier in the request being handled, and
// whether it declared the extension at all. A client that declares an
// extension with no settings gets an empty map and true. The settings are
// per request, because a 2026-07-28 client repeats its capabilities with
// each request; this is Python FastMCP's client_extension_settings.
func ClientExtension(ctx context.Context, identifier string) (map[string]any, bool) {
	declared, ok := ClientCapabilities(ctx).Extensions[identifier]
	if !ok {
		return nil, false
	}
	settings, _ := declared.(map[string]any)
	return maps.Clone(settings), true
}

// ClientSupportsExtension reports whether the client declared the MCP
// extension with the given identifier in the request being handled, such
// as "io.modelcontextprotocol/ui" for the Apps extension. It is Python
// FastMCP's client_supports_extension.
func ClientSupportsExtension(ctx context.Context, identifier string) bool {
	_, ok := ClientExtension(ctx, identifier)
	return ok
}

// ServerFrom returns the server that is handling the request in ctx, so
// that code a middleware layer or an extension calls can reach the
// registry without holding the server, as Python FastMCP's ctx.fastmcp.
// It returns false outside a request, and in a context from [Detach] that
// was not made inside one.
func ServerFrom(ctx context.Context) (*Server, bool) {
	r, ok := requestFrom(ctx)
	if !ok || r.server == nil {
		return nil, false
	}
	return r.server, true
}

// Session returns the SDK session of the request being handled, for what
// this package has no function for. It returns false outside a request, in
// a context from [Detach], and for a request that did not come from a
// session. Over a 2026-07-28 connection a session lasts for one request.
func Session(ctx context.Context) (*mcp.ServerSession, bool) {
	r, ok := requestFrom(ctx)
	if !ok {
		return nil, false
	}
	live, ok := r.src.(liveSource)
	if !ok {
		return nil, false
	}
	ss := live.session()
	return ss, ss != nil
}

// SendNotification sends a JSON-RPC notification to the client on the
// stream of the request being handled, as Python FastMCP's
// send_notification does. A 2026-07-28 connection has no other channel
// from the server, so a notification that is not related to a request has
// nowhere to go. params must encode to JSON, and nil sends none.
//
// It returns [ErrNoRequest] outside a request and when the request has no
// stream to send on, which a notification request has not, and an error
// wrapping [push.ErrClosed]'s message once the handler has returned. It
// waits until the notification is written, ctx ends, or the server's push
// timeout passes ([WithPushTimeout]).
func SendNotification(ctx context.Context, method string, params any) error {
	pusher, ok := push.From(ctx)
	if !ok {
		return ErrNoRequest
	}
	return pusher.Notify(ctx, method, params)
}

// MasksErrorDetails reports whether the server handling the request in ctx
// was built with [WithMaskErrorDetails], so that code that writes errors
// somewhere a client can read, such as a logging middleware layer, hides
// details exactly when the server does. It returns false outside a request
// and in a context from [Detach] that was not made inside one.
func MasksErrorDetails(ctx context.Context) bool {
	s, ok := ServerFrom(ctx)
	return ok && s.cfg.maskErrors
}
