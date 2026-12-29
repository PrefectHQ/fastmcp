package fastmcp

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An Extension adds an opt-in, capability-negotiated bundle of protocol
// behavior to a server (SEP-2133), as Python FastMCP's ServerExtension
// does. Register one with [WithExtension]. An extension contributes any of
// four things:
//
//   - A capability: the server advertises Settings under
//     capabilities.extensions, keyed by Identifier.
//   - Custom methods, such as tasks/get, built with [CustomMethod].
//   - A tools/call interceptor, the last step before the tool runs.
//   - A lifespan: Start runs when the server starts serving and Stop when
//     it stops.
//
// Embed [BaseExtension] in an extension's type, to get a default for
// every method except Identifier and override only what the extension
// needs. Later versions may add methods to Extension, with defaults on
// BaseExtension, so a type that embeds it keeps compiling.
type Extension interface {
	// Identifier returns the extension's reverse-DNS identifier, such as
	// "io.modelcontextprotocol/tasks".
	Identifier() string
	// Settings returns the settings the server advertises at
	// capabilities.extensions[Identifier()]. Nil advertises an empty
	// object.
	Settings() map[string]any
	// Methods returns the custom JSON-RPC methods the extension serves.
	Methods() []Method
	// InterceptToolCall wraps every tools/call. It runs after the
	// server's middleware and before the tool, and may call next to run
	// the tool, return a result of its own without calling next, or call
	// next later with a context from [Detach]. When several extensions
	// intercept, the one registered first runs outermost.
	InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next ToolCallHandler) (mcp.Result, error)
	// Start starts what the extension owns, such as a worker. The server
	// calls it once before it serves, in registration order and before
	// the providers; ctx bounds starting only. When one Start fails, the
	// server stops the extensions and providers that started and does not
	// serve.
	Start(ctx context.Context) error
	// Stop stops what Start started. The server calls it once when it
	// stops serving, after every handler has returned and the providers
	// have stopped, in the reverse of registration order.
	Stop(ctx context.Context) error
}

// A ToolCallHandler runs a tools/call: the rest of the interceptors, then
// the tool. The result is an [*mcp.CallToolResult] or another result type
// an extension defines, such as a task's. A tool that fails or panics
// returns an error, which the server turns into a tool error after the
// middleware. On a context from [Detach], nothing follows the call to do
// that, so the handler returns the tool error itself, masked as the
// server masks errors.
type ToolCallHandler func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error)

// BaseExtension implements every method of [Extension] except Identifier,
// with defaults that do nothing: no settings, no methods, an interceptor
// that calls next, and a lifespan that starts and stops nothing. Embed it
// in an extension's type.
type BaseExtension struct{}

// Settings returns nil, which advertises the extension with no settings.
func (BaseExtension) Settings() map[string]any { return nil }

// Methods returns no methods.
func (BaseExtension) Methods() []Method { return nil }

// InterceptToolCall calls next.
func (BaseExtension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next ToolCallHandler) (mcp.Result, error) {
	return next(ctx, req)
}

// Start does nothing.
func (BaseExtension) Start(context.Context) error { return nil }

// Stop does nothing.
func (BaseExtension) Stop(context.Context) error { return nil }

// A Method is a custom JSON-RPC method an extension serves. Build one with
// [CustomMethod].
type Method struct {
	name    string
	install func(*mcp.Server) error
}

// paramsPtr is the constraint go-sdk puts on a custom method's params: a
// pointer to T that implements [mcp.Params].
type paramsPtr[T any] interface {
	*T
	mcp.Params
}

// CustomMethod returns a custom method named name, such as "tasks/get",
// that decodes its params into P and answers with the R that handler
// returns. P and R implement [mcp.Params] and [mcp.Result] when they embed
// [mcp.ParamsBase] and [mcp.ResultBase].
//
// The request runs through the server's middleware like any other, and
// handler's ctx carries the request, so [Headers], [Logger], [Progress],
// [RequestID], and [ClientCapabilities] work in it. A *jsonrpc.Error that
// handler returns reaches the client as that error.
//
// [New] panics when name is a standard MCP method or when two extensions
// serve the same method.
func CustomMethod[P paramsPtr[T], R mcp.Result, T any](name string, handler func(ctx context.Context, params P) (R, error)) Method {
	return Method{
		name: name,
		install: func(s *mcp.Server) error {
			return mcp.AddReceivingCustomMethod(s, name, func(ctx context.Context, _ *mcp.ServerSession, params P) (R, error) {
				return handler(ctx, params)
			})
		},
	}
}

// WithExtension registers e on the server: its capability, its custom
// methods, its tools/call interceptor, and its lifespan. [New] panics when
// e's identifier is empty or already registered, or when one of its
// methods cannot be served.
func WithExtension(e Extension) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) { s.addExtension(e) })
	}
}

// A registeredExtension is an extension with the identifier it gave when
// it was registered, so the server does not call its code again under the
// server's lock.
type registeredExtension struct {
	id string
	Extension
}

// addExtension registers e. It reads e's identifier, methods, and settings
// before it takes s.mu, because they run e's own code, which may call back
// into the server. The server has not started serving, because the SDK
// reads the capabilities without a lock.
func (s *Server) addExtension(e Extension) {
	registered := registeredExtension{e.Identifier(), e}
	methods, settings := e.Methods(), e.Settings()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installExtension(registered, methods, settings)
}

// installExtension installs e with its methods and settings. The caller
// holds s.mu.
func (s *Server) installExtension(e registeredExtension, methods []Method, settings map[string]any) {
	if e.id == "" {
		panic("fastmcp: an extension's identifier is empty")
	}
	if s.extension(e.id) != nil {
		panic(fmt.Sprintf("fastmcp: extension %q is already registered", e.id))
	}
	// The SDK cannot unregister a custom method. Check every name before
	// installing any, so a conflict leaves the server usable after recovery.
	owners := maps.Clone(s.methods)
	for _, m := range methods {
		if owner, ok := owners[m.name]; ok {
			panic(fmt.Sprintf("fastmcp: extension %q serves method %q, which extension %q already serves", e.id, m.name, owner))
		}
		owners[m.name] = e.id
	}
	for _, m := range methods {
		if err := m.install(s.mcp); err != nil {
			panic(fmt.Sprintf("fastmcp: extension %q: %v", e.id, err))
		}
	}
	s.methods = owners
	s.caps.AddExtension(e.id, settings)
	s.extensions = append(s.extensions, e)
}

// extension returns the registered extension with the identifier id, or
// nil. The caller holds s.mu.
func (s *Server) extension(id string) Extension {
	i := slices.IndexFunc(s.extensions, func(e registeredExtension) bool { return e.id == id })
	if i < 0 {
		return nil
	}
	return s.extensions[i].Extension
}

// interceptToolCall returns call wrapped in every extension's interceptor,
// the first registered outermost.
func (s *Server) interceptToolCall(call ToolCallHandler) ToolCallHandler {
	s.mu.Lock()
	extensions := slices.Clone(s.extensions)
	s.mu.Unlock()
	for _, e := range slices.Backward(extensions) {
		next := call
		call = func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
			return e.InterceptToolCall(ctx, req, next)
		}
	}
	return call
}
