package fastmcp

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/push"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// protocolVersion is the one MCP protocol version this server speaks.
const protocolVersion = "2026-07-28"

// stateKeyEnv names the environment variable that holds the request state
// secret when [WithStateKey] is not given.
const stateKeyEnv = "FASTMCP_REQUEST_STATE_KEY"

// minStateKeyLen is the shortest request state secret New accepts, in
// bytes. HKDF cannot add entropy, so a shorter secret would make a weaker
// AES-256 key.
const minStateKeyLen = 32

// A Server is an MCP server. Build one with [New], register tools,
// resources, and prompts on it, then serve it.
type Server struct {
	name string
	cfg  serverConfig
	mcp  *mcp.Server

	// caps is the capabilities value the SDK server copies on every
	// request. Extensions add to it, which is only safe before the server
	// starts serving.
	caps *mcp.ServerCapabilities

	// changes tells subscribers which component lists changed.
	changes *changeBus
	// generation counts the list changes the bus has published.
	generation atomic.Uint64
	// cacheID separates servers that write to the same persistent store.
	cacheID string
	// sdkExposed and hasMounts are guarded by mu. The response cache cannot
	// observe changes to the SDK registry or another server's caller rules.
	sdkExposed, hasMounts bool

	// adding serializes adding components, from the duplicate check to
	// the registration, so that WithOnDuplicate holds for concurrent adds.
	adding sync.Mutex

	// life is the lock that serializes Start and Shutdown, held by
	// sending to it. It guards started, the extensions and providers whose
	// lifespan is running, which is nil when none is, and the holders of
	// that lifespan: the server's own Start, and the parents it is mounted
	// on that started it.
	life        chan struct{}
	started     []lifespanPart
	selfHeld    bool
	parentHolds int

	sealer    stateSealer
	randomKey bool

	running *running

	// serving is set once anything can send requests to the server.
	serving atomic.Bool

	// everStarted is set when Start first succeeds, and warnedNotStarted
	// when Handler or InMemory has warned that it never ran, so that the
	// warning is logged once.
	everStarted atomic.Bool
	// shutDown is set when Shutdown begins and cleared by Start.
	shutDown atomic.Bool
	// stop is closed when the server starts to shut down; see [Stopping].
	stop stopSignal
	// httpServers holds each *http.Server that has served Handler, so
	// that each registers the stop once.
	httpServers      sync.Map
	warnedNotStarted atomic.Bool

	// mu guards the fields below it, which registration writes and request
	// handlers read.
	mu sync.Mutex
	// registered holds the key of every component registered through this
	// package, so that registering a second one under the same key follows
	// the server's duplicate behavior.
	registered map[componentKey]bool
	// advertised maps the SDK form of each template whose author wrote
	// another, such as "git://{git%2Dref}", to the template the SDK lists
	// and the form its author wrote. Re-registering a template replaces its
	// entry.
	advertised map[string]advertisedTemplate
	// boundTools maps each of the server's own tools whose input schema
	// binds Mcp-Param-* headers to the tool registered with the SDK, which
	// binds none, and the tool as clients list it (see registeredTool).
	boundTools map[string]boundTool
	// appLinks maps each tool that links to an app page to the page's URI.
	appLinks map[string]string
	// routes holds the resource templates in registration order.
	routes []*templateRoute
	// skills holds the served skills by name.
	skills map[string]*skills.Skill
	// providers serve components outside the SDK's registry, in the order
	// they were added.
	providers []Provider
	// transforms change every component the server serves, in the order
	// they were added.
	transforms []Transform
	// extensions are the registered extensions in registration order, and
	// methods maps each custom method to the identifier of the extension
	// that serves it.
	extensions []registeredExtension
	methods    map[string]string
	// middleware is the chain the dispatcher runs around its routing, the
	// first layer outermost. It is empty until middleware is added.
	middleware []dispatchWrapper
	// completion answers the completion requests that no completer in
	// completers does, and is nil without WithCompletion.
	completion CompletionHandler
	completers map[completerKey]CompleteFunc
	// sentinelMu serializes the add and remove of a list-changed
	// placeholder.
	sentinelMu sync.Mutex
	// mount is what the server needs when it is mounted on others.
	mount mountState
	// sdk is go-sdk's handler of every method, which the dispatcher runs
	// after its routing. New sets it once.
	sdk mcp.MethodHandler
	// middlewares are the values added with AddMiddleware, in the order
	// added, for code that asks every middleware something outside the
	// chain, such as checkResourceAccess.
	middlewares []Middleware
	// componentAuth holds the checks of the server's own components that
	// have them; see authorizeComponent.
	componentAuth map[componentKey]componentAuth
	// falseHints holds, for each tool of the server's own, the hints that
	// were set to false on purpose, which the manifest shows as false and
	// not as null.
	falseHints map[string]falseHints
	// subscriptions counts the open subscriptions to resources, which
	// NotifyResourceUpdated delivers through after checking each
	// subscriber.
	subscriptions map[subscription]int
	// listens holds the open subscriptions/listen streams, so that a
	// list-changed notification reaches only those whose caller sees the
	// change; see screenListChanges.
	listens listens
	// http holds the routes and the Server Card that HTTP serves beside
	// the MCP endpoint.
	http httpState
	// visibility holds the rules of Enable and Disable in the order they
	// were added, and versionFilters the filters of AddVersionFilter.
	visibility     []visibilityRule
	versionFilters []VersionFilter
	// versioned serves the server's own components that have a version.
	versioned *versionedComponents
	// sessions is the store of session state and per-caller visibility
	// rules; see WithSessionStore.
	sessions sessionStore
}

// componentKey names a registered component: its kind, such as "tool",
// and its name or URI.
type componentKey struct{ kind, key string }

// New returns a server with the given name, which clients see in the
// discover result and which sealed request state is bound to.
//
// New panics when the request state secret from [WithStateKey] or the
// FASTMCP_REQUEST_STATE_KEY environment variable is shorter than 32 bytes.
// An empty environment variable counts as unset, but an empty secret given
// to WithStateKey does not. It also panics when [WithPageSize] is given a
// negative size, and when an extension from [WithExtension] cannot be
// registered.
//
// New reads FASTMCP_MASK_ERROR_DETAILS, which turns on
// [WithMaskErrorDetails] when it is 1, true, t, yes, y, or on, in any case.
// It panics when the variable is set to anything but those or 0, false, f,
// no, n, or off, the empty value included, as a Python FastMCP server
// refuses to start with such a value, unless WithMaskErrorDetails is
// given, which masks whatever the variable says.
func New(name string, opts ...ServerOption) *Server {
	cfg := serverConfig{
		version:   Version(),
		stateTTL:  10 * time.Minute,
		logger:    slog.Default(),
		env:       os.Getenv,
		lookupEnv: os.LookupEnv,
	}
	for _, o := range opts {
		o(&cfg)
	}
	// The dispatcher pages lists itself, so a negative size would
	// otherwise surface as a panic on the first list request.
	if cfg.pageSize < 0 {
		panic(fmt.Sprintf("fastmcp: page size %d is negative", cfg.pageSize))
	}
	if !cfg.maskErrors {
		mask, err := maskErrorDetailsSetting(cfg.lookupEnv)
		if err != nil {
			panic(err.Error())
		}
		cfg.maskErrors = mask
	}

	s := &Server{
		name:       name,
		cacheID:    rand.Text(),
		cfg:        cfg,
		registered: map[componentKey]bool{},
		advertised: map[string]advertisedTemplate{},
		boundTools: map[string]boundTool{},
		skills:     map[string]*skills.Skill{},
		appLinks:   map[string]string{},
		methods:    map[string]string{},
		completers: map[completerKey]CompleteFunc{},
		running:    &running{},
		life:       make(chan struct{}, 1),
		changes:    newChangeBus(),
	}
	s.versioned = newVersionedComponents(s)
	secret := cfg.stateKey
	if !cfg.stateKeySet {
		secret = []byte(cfg.env(stateKeyEnv))
	}
	if !cfg.stateKeySet && len(secret) == 0 {
		secret = make([]byte, minStateKeyLen)
		must.Value(rand.Read(secret))
		s.randomKey = true
	}
	if len(secret) < minStateKeyLen {
		panic(fmt.Sprintf("fastmcp: the request state secret is %d bytes; it must be at least %d", len(secret), minStateKeyLen))
	}
	s.sealer = newStateSealer(secret)

	// Explicit capabilities, because a nil value lets the SDK choose what
	// to advertise.
	s.caps = &mcp.ServerCapabilities{
		Tools:     &mcp.ToolCapabilities{ListChanged: true},
		Resources: &mcp.ResourceCapabilities{ListChanged: true, Subscribe: true},
		Prompts:   &mcp.PromptCapabilities{ListChanged: true},
		// 2026-07-28 deprecates logging, but clients still read log
		// notifications, and Logger sends them.
		Logging: &mcp.LoggingCapabilities{}, //nolint:staticcheck // SA1019: see above

	}
	sdkOpts := &mcp.ServerOptions{
		Instructions:              cfg.instructions,
		PageSize:                  sdkPageSize,
		Capabilities:              s.caps,
		SupportedProtocolVersions: []string{protocolVersion},
		SubscribeHandler:          s.acceptSubscription,
		UnsubscribeHandler:        s.endSubscription,
	}
	if cfg.cache != nil {
		cache := *cfg.cache
		sdkOpts.SetCacheable = func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			// A TTL or scope that a resource's handler set stays.
			if c.CacheScope == "" && c.TTLMs == 0 {
				*c = cache
			}
		}
	}
	s.mcp = mcp.NewServer(&mcp.Implementation{
		Name:        name,
		Version:     cfg.version,
		Title:       cfg.display.title,
		Description: cfg.display.description,
		WebsiteURL:  cfg.display.websiteURL,
		Icons:       cfg.display.icons,
	}, sdkOpts)
	s.changes.listen(s.countGeneration)
	s.changes.listen(s.countAnnouncements)
	s.changes.listen(s.notifyListeners)
	s.mcp.AddSendingMiddleware(s.screenListChanges)
	// One dispatcher, inside the count of running handlers, so the port
	// owns the order of everything that runs around a request. push.Scope
	// comes first, so that every layer can push on the request's stream
	// and no push follows the response.
	// httpScope comes before them all, because the HTTP endpoint runs the
	// notifications it receives through the chain itself. stdioScope comes
	// next, so that every layer sees the context that Run's shutdown
	// timeout ends.
	s.mcp.AddReceivingMiddleware(httpScope, stdioScope, push.Scope, s.running.track, s.dispatch)
	for _, setup := range cfg.setup {
		setup(s)
	}
	return s
}

// changed tells the change bus that the list a component of kind appears
// in changed. Callers call it after the SDK's registry has the change, so
// a subscriber that lists in response sees it.
func (s *Server) changed(kind string) { s.changes.publish(changeKinds[kind]) }

// unregister forgets the keys of components that were removed, so that
// registering one again does not warn.
func (s *Server) unregister(kind string, keys ...string) {
	s.mu.Lock()
	for _, key := range keys {
		delete(s.registered, componentKey{kind, key})
	}
	s.mu.Unlock()
	s.changed(kind)
}

// MCP returns the SDK server, for anything this package does not wrap.
//
// Calling MCP counts as starting to serve, because the caller can connect
// the SDK server to a transport directly. Response caching on this server
// stops because mutations through the returned registry can occur at any time.
func (s *Server) MCP() *mcp.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serving.Store(true)
	s.sdkExposed = true
	return s.mcp
}

// markServing records that requests may now reach the server, after which
// AddSkill panics because the SDK reads the capabilities without a lock.
func (s *Server) markServing() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serving.Store(true)
}

func (s *Server) getenv(key string) string { return s.cfg.env(key) }

// randomStateKey reports whether the request state secret is random for
// this process. Another process cannot unseal state sealed with it.
func (s *Server) randomStateKey() bool { return s.randomKey }

func (s *Server) logger() *slog.Logger { return s.cfg.logger }

// Logger returns the logger the server writes its own messages to, which
// [WithLogger] sets, so that an extension that runs work after its
// request has ended, such as a background task, logs where the server
// logs. [Logger], the package function, sends records to the client.
func (s *Server) Logger() *slog.Logger { return s.logger() }
