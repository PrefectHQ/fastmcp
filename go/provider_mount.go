package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// Mount serves child's tools, resources, templates, prompts, and skills
// through s, live: what child serves when a request arrives is what s
// serves, so a component added to child after mounting is served at once,
// and clients listening to s hear of it. Python FastMCP's mount.
//
// A request for one of child's components runs child's middleware and
// tools/call interceptors, inside s's middleware, and then child's
// handler, which sees the client's request: its headers, its access
// token, and its capabilities. s translates child's errors once, after its
// own middleware, as it translates its own; when child masks error
// details, so do the errors s sends for it, whether or not s does. A masked
// error names the tool or URI the client called.
//
// [WithNamespace] puts child's components in a [Namespace]: with
// WithNamespace("weather"), child's tool "forecast" is "weather_forecast"
// and its resource "data://cities" is "data://weather/cities". Without
// one, child's components keep their names, and s's own components, and
// those of providers added earlier, win a name both serve. [WithToolNames]
// renames child's tools before the namespace applies.
//
// When child serves skills, s registers the skills extension, and
// skills/list on s lists child's skills, in the namespace: those child's
// skills/list returns through child's middleware, less any that would nest
// in a skill s already serves. That changes s's
// capabilities, so Mount panics when s is serving without the skills
// extension, as [Server.AddSkill] does. A skill added to child after
// mounting is listed only when s has the skills extension.
//
// [Server.Start] on s starts child's extensions and providers, and
// [Server.Shutdown] stops them. A child mounted on several servers, or
// also started on its own, starts with the first of them to start and
// stops with the last to stop.
//
// Mount panics when child is s, or when child, or a server mounted on it,
// already serves s's components: a request would loop. HTTP serves
// child's routes, those [Server.HandleFunc] adds, beside s's own, and s's
// route wins a path both have, as in Python FastMCP.
func (s *Server) Mount(child *Server, opts ...ProviderOption) {
	if child == s {
		panic("fastmcp: a server cannot be mounted on itself")
	}
	child.mu.Lock()
	_, childSkills := child.extension(skills.ExtensionID).(skillsExtension)
	child.mu.Unlock()
	if childSkills {
		s.mu.Lock()
		msg := s.installSkillsExtension("Mount", true)
		s.mu.Unlock()
		if msg != "" {
			panic(msg)
		}
	}
	s.AddProvider(&mountedServer{child: child}, opts...)
}

// A ProviderOption changes how [Server.AddProvider] or [Server.Mount]
// serves a provider's components.
type ProviderOption func(*providerConfig)

type providerConfig struct {
	namespace Namespace
	toolNames map[string]string
}

// WithNamespace serves the provider's components in [Namespace](prefix).
// Python FastMCP's namespace argument to add_provider and mount. An empty
// prefix leaves the names as they are.
func WithNamespace(prefix string) ProviderOption {
	return func(c *providerConfig) { c.namespace = Namespace(prefix) }
}

// WithToolNames serves each tool that names maps from under its new name,
// before any namespace applies: with WithToolNames(map[string]string{"get":
// "fetch"}) and WithNamespace("api"), the tool get is api_fetch. A renamed
// tool is not served under its old name. Python FastMCP's tool_names
// argument to mount.
func WithToolNames(names map[string]string) ProviderOption {
	return func(c *providerConfig) { c.toolNames = names }
}

// wrap returns p as the options serve it.
func (c providerConfig) wrap(p Provider) Provider {
	if len(c.toolNames) > 0 {
		p = renameTools(p, c.toolNames)
	}
	return c.namespace.Provider(p)
}

// A serverHolder is a provider that serves the components of other
// servers, which the cycle check and change forwarding follow.
type serverHolder interface{ servedServers() []*Server }

// servedServers returns the servers whose components p serves.
func servedServers(p Provider) []*Server {
	if h, ok := p.(serverHolder); ok {
		return h.servedServers()
	}
	return nil
}

// serves reports whether p serves target's components, directly or
// through servers mounted on the servers it serves.
func serves(p Provider, target *Server) bool {
	seen := map[*Server]bool{}
	pending := servedServers(p)
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		if next == target {
			return true
		}
		if seen[next] {
			continue
		}
		seen[next] = true
		for _, child := range next.currentProviders() {
			pending = append(pending, servedServers(child)...)
		}
	}
	return false
}

// forwardChanges makes every change to the servers p serves a change to s,
// once per server, so that clients listening to s hear of components added
// to a mounted server.
func (s *Server) forwardChanges(p Provider) {
	for _, child := range servedServers(p) {
		child.mount.mu.Lock()
		if child.mount.parents == nil {
			child.mount.parents = map[*Server]bool{}
		}
		known := child.mount.parents[s]
		child.mount.parents[s] = true
		child.mount.mu.Unlock()
		if !known {
			child.changes.relay(func(set changeSet, hops int) {
				// AddProvider refuses a loop, so only a deeper composition
				// than any server needs reaches this; stopping it keeps a
				// loop made some other way from recursing until the stack
				// runs out.
				if hops >= maxForwardHops {
					s.logger().Error("fastmcp: a list change was forwarded through too many mounted servers; dropping it", "hops", hops)
					return
				}
				s.changes.publishAt(set, hops+1)
			})
		}
	}
}

// maxForwardHops is the most mounted servers a list change passes through
// on its way up.
const maxForwardHops = 64

// composing serializes the loop check and the change it checks, across
// every server, so that two servers mounted on each other from two
// goroutines cannot both pass the check. A lock per server cannot, because
// the check reads every server below the one being added to.
var composing sync.Mutex

// mountState is what a server needs when it is mounted on others.
type mountState struct {
	mu sync.Mutex
	// session is a session of the server's SDK server, which requests
	// routed to it carry, because the SDK serves the server of a request's
	// session. It is connected once and closed at once: the SDK reads only
	// its server.
	session *mcp.ServerSession
	// parents are the servers its changes are forwarded to.
	parents map[*Server]bool
}

// mountSession returns the session that requests routed to s carry.
func (s *Server) mountSession() *mcp.ServerSession {
	s.mount.mu.Lock()
	defer s.mount.mu.Unlock()
	if s.mount.session == nil {
		serverEnd, clientEnd := mcp.NewInMemoryTransports()
		ctx := context.Background()
		// The session speaks the server's protocol without an initialize,
		// so that the SDK passes a result that asks for input up to the
		// parent's client instead of asking this session's absent client.
		state := &mcp.ServerSessionState{NegotiatedProtocolVersion: protocolVersion}
		s.mount.session = must.Value(s.mcp.Connect(ctx, serverEnd, &mcp.ServerSessionOptions{State: state}))
		must.OK(must.Value(clientEnd.Connect(ctx)).Close())
	}
	return s.mount.session
}

// mountedServer is a [Provider] that serves a mounted server's components
// through its middleware and routing.
type mountedServer struct {
	child *Server
	// listsOwn is set when the server lists its own components through a
	// mountedServer, as Manifest does, so that they are not marked as
	// mounted.
	listsOwn bool
}

func (m *mountedServer) servedServers() []*Server { return []*Server{m.child} }

// serve runs req through the child's middleware chain and routing, and
// returns the result, its errors masked as the child masks them.
func (m *mountedServer) serve(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
	terminal := func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return m.child.route(ctx, method, req, m.child.sdk)
	}
	ctx = withClientCall(ctx)
	res, err := m.child.serveChain(ctx, method, req, terminal)
	return res, m.child.maskForParent(err, clientCall(ctx))
}

// clientCallKey marks the call the client sent, as a binding, in the
// context of a request that reaches a mounted server.
type clientCallKey struct{}

// withClientCall records the call that the request of the chain ctx is in
// makes, unless an outer mount recorded it already: the outermost chain's
// request is the client's.
func withClientCall(ctx context.Context) context.Context {
	if _, ok := ctx.Value(clientCallKey{}).(binding); ok {
		return ctx
	}
	var b binding
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		switch r := state.req.(type) {
		case *mcp.CallToolRequest:
			b = binding{Method: "tools/call", Name: r.Params.Name}
		case *mcp.ReadResourceRequest:
			b = binding{Method: "resources/read", Name: r.Params.URI}
		case *mcp.GetPromptRequest:
			b = binding{Method: "prompts/get", Name: r.Params.Name}
		}
	}
	return context.WithValue(ctx, clientCallKey{}, b)
}

// Mounted reports whether ctx is in a request that a mounted server is
// serving for the server that [Server.Mount] mounted it on: in the
// mounted server's middleware, its tools/call interceptors, and its
// handlers. The client's request reached the outermost server, so an
// extension uses Mounted to tell a call the client made from one that a
// parent server passed on, as Python FastMCP's tasks extension does.
func Mounted(ctx context.Context) bool {
	_, ok := ctx.Value(clientCallKey{}).(binding)
	return ok
}

// clientCall returns the call withClientCall recorded.
func clientCall(ctx context.Context) binding {
	b, _ := ctx.Value(clientCallKey{}).(binding)
	return b
}

// lookupTool finds the child's tool by name as the child's routing
// resolves it: in the child's own registry, then in its providers in
// order. It runs no middleware, neither the child's nor that of servers
// mounted on the child, which are asked the same way, so checking a call
// shows no middleware a tools/list the client never sent.
func (m *mountedServer) lookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	session := m.child.mountSession()
	if tool, found := cachedTool(ctx, boundListKey{m.child, session}, name, func() []*mcp.Tool {
		req := &mcp.ListToolsRequest{Session: session, Extra: callerExtra(ctx), Params: &mcp.ListToolsParams{}}
		// The SDK lists its registry whole, in one page, and fails only
		// for a bad cursor, which this request does not send.
		res, _ := m.child.listBoundTools(m.child.sdk)(ctx, "tools/list", req)
		list, _ := res.(*mcp.ListToolsResult)
		return list.Tools
	}); found {
		return tool, true
	}
	for i, p := range m.child.currentProviders() {
		if tool, found := m.child.providerTool(ctx, i, p, name); found {
			return tool, true
		}
	}
	return nil, false
}

// list runs a list request through the child and returns its result.
func list[R mcp.Result](ctx context.Context, m *mountedServer, method string, req mcp.Request) (R, error) {
	var zero R
	res, err := m.serve(ctx, method, req)
	if err != nil {
		return zero, err
	}
	typed, ok := res.(R)
	if !ok {
		return zero, fmt.Errorf("fastmcp: mounted server %q returned a %T for %s", m.child.name, res, method)
	}
	return typed, nil
}

// callerExtra returns the transport details of the request whose chain ctx
// is in, which a list request to the child carries so that the child sees
// the same caller.
func callerExtra(ctx context.Context) *mcp.RequestExtra {
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		return state.req.GetExtra()
	}
	return nil
}

func (m *mountedServer) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	res, err := list[*mcp.ListToolsResult](ctx, m, "tools/list",
		&mcp.ListToolsRequest{Session: m.child.mountSession(), Extra: callerExtra(ctx), Params: &mcp.ListToolsParams{}})
	if err != nil {
		return nil, err
	}
	return markMounted(ctx, m, res.Tools, func(t *mcp.Tool) *mcp.Meta { return &t.Meta }), nil
}

func (m *mountedServer) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	res, err := list[*mcp.ListResourcesResult](ctx, m, "resources/list",
		&mcp.ListResourcesRequest{Session: m.child.mountSession(), Extra: callerExtra(ctx), Params: &mcp.ListResourcesParams{}})
	if err != nil {
		return nil, err
	}
	return markMounted(ctx, m, res.Resources, func(r *mcp.Resource) *mcp.Meta { return &r.Meta }), nil
}

func (m *mountedServer) ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	res, err := list[*mcp.ListResourceTemplatesResult](ctx, m, "resources/templates/list",
		&mcp.ListResourceTemplatesRequest{
			Session: m.child.mountSession(), Extra: callerExtra(ctx), Params: &mcp.ListResourceTemplatesParams{},
		})
	if err != nil {
		return nil, err
	}
	return markMounted(ctx, m, res.ResourceTemplates, func(t *mcp.ResourceTemplate) *mcp.Meta { return &t.Meta }), nil
}

func (m *mountedServer) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	res, err := list[*mcp.ListPromptsResult](ctx, m, "prompts/list",
		&mcp.ListPromptsRequest{Session: m.child.mountSession(), Extra: callerExtra(ctx), Params: &mcp.ListPromptsParams{}})
	if err != nil {
		return nil, err
	}
	return markMounted(ctx, m, res.Prompts, func(pr *mcp.Prompt) *mcp.Meta { return &pr.Meta }), nil
}

// CallTool calls the child's tool, and reports false when the child
// serves no tool by that name.
func (m *mountedServer) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	res, err := m.serve(ctx, "tools/call",
		&mcp.CallToolRequest{Session: m.child.mountSession(), Extra: req.Extra, Params: req.Params})
	if sdkRefused(err, fmt.Sprintf("unknown tool %q", req.Params.Name)) {
		return nil, false, nil
	}
	return res, true, err
}

// ReadResource reads the child's resource, and reports false when the
// child serves nothing at the URI.
func (m *mountedServer) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	res, err := m.serve(ctx, "resources/read",
		&mcp.ReadResourceRequest{Session: m.child.mountSession(), Extra: req.Extra, Params: req.Params})
	if sdkRefused(err, "Resource not found") {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	read, ok := res.(*mcp.ReadResourceResult)
	if !ok {
		return nil, true, fmt.Errorf("fastmcp: mounted server %q returned a %T for resources/read", m.child.name, res)
	}
	return read, true, nil
}

// GetPrompt renders the child's prompt, and reports false when the child
// serves no prompt by that name.
func (m *mountedServer) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	res, err := m.serve(ctx, "prompts/get",
		&mcp.GetPromptRequest{Session: m.child.mountSession(), Extra: req.Extra, Params: req.Params})
	if sdkRefused(err, fmt.Sprintf("unknown prompt %q", req.Params.Name)) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	got, ok := res.(*mcp.GetPromptResult)
	if !ok {
		return nil, true, fmt.Errorf("fastmcp: mounted server %q returned a %T for prompts/get", m.child.name, res)
	}
	return got, true, nil
}

// Start starts the child's lifespan, unless it is running, and holds it
// until Stop.
func (m *mountedServer) Start(ctx context.Context) error { return m.child.holdForParent(ctx) }

// Stop drops the parent's hold on the child's lifespan, which stops when
// the child's own Start and every parent that started it have stopped.
func (m *mountedServer) Stop(ctx context.Context) error { return m.child.releaseForParent(ctx) }

// Skills returns the skills the child serves, by path, for the parent's
// skills extension: those that the child's skills/list returns, after the
// child's middleware, as for every other component the parent serves from
// it. A middleware that refuses skills/list leaves the child's skills out
// of the parent's skills/list, skills/get, and resources/directory/read.
func (m *mountedServer) Skills(ctx context.Context) (map[string]*skills.Skill, error) {
	var catalog map[string]*skills.Skill
	terminal := func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		catalog = m.child.skillCatalog(ctx)
		entries := make([]skills.Entry, 0, len(catalog))
		for path, skill := range catalog {
			entries = append(entries, skill.EntryAt(path))
		}
		return &skills.ListResult{Skills: entries}, nil
	}
	req := &mcp.ServerRequest[*skills.ListParams]{
		Session: m.child.mountSession(), Extra: callerExtra(ctx), Params: &skills.ListParams{},
	}
	res, err := m.child.serveChain(ctx, "skills/list", req, terminal)
	if err != nil {
		return nil, err
	}
	list, ok := res.(*skills.ListResult)
	if !ok {
		return nil, fmt.Errorf("fastmcp: mounted server %q returned a %T for skills/list", m.child.name, res)
	}
	byURI := make(map[string]string, len(catalog))
	for path, skill := range catalog {
		byURI[skill.EntryAt(path).URI] = path
	}
	kept := map[string]*skills.Skill{}
	for _, e := range list.Skills {
		if path, ok := byURI[e.URI]; ok {
			kept[path] = catalog[path]
		}
	}
	return kept, nil
}

// maskForParent returns err as s's own boundary would show it when s
// masks error details, so that a parent that does not mask still sends
// what s would. A component's failure stays a failure, so the parent's
// boundary still makes a tool error of it, with only the masked message
// left to show. Protocol errors pass through, as s's boundary passes them.
//
// A failure of the call the client made is renamed to client's name for
// it, so that a masked message names the namespaced tool or URI the
// client called, not the one inside s.
func (s *Server) maskForParent(err error, client binding) error {
	if err == nil {
		return nil
	}
	f, failed := errors.AsType[*failure](err)
	if failed && f.call.Method == client.Method {
		f = &failure{call: binding{Method: client.Method, Name: client.Name, Args: f.call.Args}, err: err}
		err = f
	}
	if !s.cfg.maskErrors {
		return err
	}
	if _, ok := errors.AsType[*jsonrpc.Error](err); ok && !failed {
		return err
	}
	if errors.Is(err, ErrNotFound) {
		return err
	}
	shown := s.visible(f, err, true)
	if !failed {
		return shown
	}
	if e, ok := errors.AsType[*Error](shown); ok {
		return &failure{call: f.call, err: e}
	}
	return &failure{call: f.call, err: &Error{err: shown}}
}
