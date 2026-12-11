package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolProvider returns the provider whose tool a tools/call for name
// runs, and the provider's own name for the tool, through the server's
// transforms, the namespaces, renames, and transforms of
// [Server.AddProvider], and into mounted servers. It returns false for a
// tool a server registered itself, for a tool a transform serves of its
// own, for a name nobody serves, and outside a request. An extension uses it to ask the provider
// about the tool, through an interface of its own that the provider may
// implement, as the tasks extension asks whether a tool may run as a
// task.
func ToolProvider(ctx context.Context, name string) (Provider, string, bool) {
	state, ok := ctx.Value(chainKey{}).(*chainState)
	if !ok {
		return nil, "", false
	}
	path, found := state.server.toolPath(ctx, name)
	if !found || path.provider == nil {
		return nil, "", false
	}
	return path.provider, path.name, true
}

// MountedTool returns the server mounted on s that serves s's tool name,
// and that server's name for the tool, through s's transforms and the
// namespaces, renames, and transforms of [Server.Mount]. It returns false for a tool s or one of its own
// providers serves, for a name nobody serves, and outside a request. The
// mounted server may serve the tool from a server mounted on it in turn;
// ask it with its own MountedTool. An extension uses it to ask the mounted
// server's extension about the tool, as the tasks extension asks for the
// mode a mounted server gives a tool.
func (s *Server) MountedTool(ctx context.Context, name string) (*Server, string, bool) {
	path, found := s.toolPath(ctx, name)
	if !found || len(path.servers) < 2 {
		return nil, "", false
	}
	next := path.servers[1]
	return next.server, next.name, true
}

// A toolPath is how a server serves a tool: the servers the tool passes
// through, the first the one asked, each with its name for the tool, and
// the provider at the end with its own name for the tool. The provider is
// nil when the tool is the last server's own.
type toolPath struct {
	servers  []namedAt
	provider Provider
	name     string
}

// namedAt is a server and its name for a tool.
type namedAt struct {
	server *Server
	name   string
}

// toolPath walks s's tool name as the routing finds it: through s's
// transforms to the name below them, past a tool the caller may not see, to the twin that stands in for a disabled one, else
// s's own tools first, then each provider in order, through every
// provider that serves another's tools. It returns false outside a request and for a name
// nobody serves.
func (s *Server) toolPath(ctx context.Context, name string) (toolPath, bool) {
	state, ok := ctx.Value(chainKey{}).(*chainState)
	if !ok {
		return toolPath{}, false
	}
	session, extra := s.lookupSession(ctx, state)
	var path toolPath
	found := s.walkTool(withToolLookups(ctx), session, extra, name, &path)
	return path, found
}

// lookupSession returns the session and transport details that s finds
// tools with for the request in state: the request's own on the server it
// reached, and s's mount session with the caller's details on a server
// mounted below it.
func (s *Server) lookupSession(ctx context.Context, state *chainState) (*mcp.ServerSession, *mcp.RequestExtra) {
	session, extra := s.mountSession(), callerExtra(ctx)
	if state.server == s {
		session, _ = state.req.GetSession().(*mcp.ServerSession)
	}
	return session, extra
}

// walkTool adds s and what serves its tool name to path.
func (s *Server) walkTool(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string, path *toolPath) bool {
	path.servers = append(path.servers, namedAt{s, name})
	name, served := s.toolNameBelow(ctx, session, extra, name)
	if !served {
		return false
	}
	twin, _, refused := s.screenTool(ctx, session, extra, name)
	switch {
	case refused:
		return false
	case twin != nil:
		return follow(ctx, twin, name, path)
	}
	if _, own := s.sdkTool(ctx, session, extra, name); own {
		return true
	}
	for i, p := range s.currentProviders() {
		if _, listed := s.providerTool(ctx, i, p, name); listed {
			return follow(ctx, p, name, path)
		}
	}
	return false
}

// A ToolOwner is a [Provider] that serves another provider's tools, such
// as a wrapper that logs or caches the calls it passes on. ToolOwner
// returns the provider that serves the wrapper's tool name, and that
// provider's name for it, so that [ToolProvider] looks through the
// wrapper: a wrapper around a provider that forbids tasks, such as a
// [ProxyProvider], keeps its tools from running as tasks only when it is
// a ToolOwner. The server calls ToolOwner only for a name the wrapper
// lists.
type ToolOwner interface {
	Provider
	ToolOwner(ctx context.Context, name string) (Provider, string)
}

// A toolOwner is one of this package's providers that serves another
// provider's or server's tools: it follows its tool name to what serves
// it, adding to path. [ToolProvider] and [Server.MountedTool] both walk
// through it.
type toolOwner interface {
	toolOwner(ctx context.Context, name string, path *toolPath) bool
}

// follow adds what p serves its tool name from to path.
func follow(ctx context.Context, p Provider, name string, path *toolPath) bool {
	switch o := p.(type) {
	case toolOwner:
		return o.toolOwner(ctx, name, path)
	case ToolOwner:
		inner, innerName := o.ToolOwner(ctx, name)
		return follow(ctx, inner, innerName, path)
	}
	path.provider, path.name = p, name
	return true
}

func (p *namespaced) toolOwner(ctx context.Context, name string, path *toolPath) bool {
	// The routing found the tool in the namespace, so the name has it.
	inner, _ := p.ns.innerName(name)
	return follow(ctx, p.inner, inner, path)
}

func (r *renamedTools) toolOwner(ctx context.Context, name string, path *toolPath) bool {
	if from, ok := r.original[name]; ok {
		name = from
	}
	return follow(ctx, r.Provider, name, path)
}

func (w withSkills) toolOwner(ctx context.Context, name string, path *toolPath) bool {
	return follow(ctx, w.Provider, name, path)
}

// The server's own versioned tools are its own, not a provider's.
func (*versionedComponents) toolOwner(context.Context, string, *toolPath) bool { return true }

func (m *mountedServer) toolOwner(ctx context.Context, name string, path *toolPath) bool {
	return m.child.walkTool(ctx, m.child.mountSession(), callerExtra(ctx), name, path)
}
