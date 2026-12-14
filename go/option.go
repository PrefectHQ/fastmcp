package fastmcp

import (
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A ServerOption configures a [Server] in [New].
type ServerOption func(*serverConfig)

type serverConfig struct {
	version      string
	instructions string
	maskErrors   bool
	stateKey     []byte
	stateKeySet  bool
	stateTTL     time.Duration
	pageSize     int
	cache        *mcp.Cacheable
	logger       *slog.Logger
	env          func(string) string
	lookupEnv    func(string) (string, bool)
	auth         AuthProvider
	pushTimeout  time.Duration
	display      serverDisplay
	onDuplicate  DuplicateBehavior
	telemetry    Telemetry
	// setup runs, in order, on the new server once New has built it, for
	// options that act on the server rather than configure it, such as
	// WithExtension.
	setup []func(*Server)
}

// WithVersion sets the server version that clients see in the discover
// result. The default is the version of this module.
func WithVersion(version string) ServerOption {
	return func(c *serverConfig) { c.version = version }
}

// WithInstructions sets the instructions that clients see in the discover
// result, which tell a model how to use the server.
func WithInstructions(instructions string) ServerOption {
	return func(c *serverConfig) { c.instructions = instructions }
}

// WithMaskErrorDetails hides the message of every handler error that does
// not wrap an [*Error]. The client sees a generic message, and the server
// logs the original error.
func WithMaskErrorDetails() ServerOption {
	return func(c *serverConfig) { c.maskErrors = true }
}

// WithStateKey sets the secret that seals the request state sent to clients
// between rounds of an input-required call. It must be at least 32 bytes.
// Every replica of a server behind one URL needs the same secret, because
// a retry can reach any of them. Without this option the server reads the
// FASTMCP_REQUEST_STATE_KEY environment variable, and without that, or when
// that variable is empty, it uses a random secret for the life of the
// process.
//
// The secret should be random bytes, such as the output of
// "openssl rand 32"; a passphrase of 32 characters has far less entropy
// than 32 random bytes. [New] panics when the secret given here is shorter
// than 32 bytes, an empty or nil one included, so that a key read from an
// unset variable does not silently become a random one.
func WithStateKey(secret []byte) ServerOption {
	return func(c *serverConfig) { c.stateKey, c.stateKeySet = slices.Clone(secret), true }
}

// WithStateTTL sets how long sealed request state stays valid after the
// server sends it. The default is 10 minutes.
func WithStateTTL(ttl time.Duration) ServerOption {
	return func(c *serverConfig) { c.stateTTL = ttl }
}

// WithPageSize sets the most items one page of a list result holds, for
// the tools, resources, resource templates, and prompts lists and for
// skills/list. The default, and the size 0 sets, is the SDK's
// [mcp.DefaultPageSize]. [New] panics when n is negative.
func WithPageSize(n int) ServerOption {
	return func(c *serverConfig) { c.pageSize = n }
}

// WithCache sets the ttlMs and cacheScope fields of every result that has
// them: server/discover, the list methods, and resources/read. The scope is
// "public" or "private".
func WithCache(ttl time.Duration, scope string) ServerOption {
	return func(c *serverConfig) {
		c.cache = &mcp.Cacheable{TTLMs: int(ttl.Milliseconds()), CacheScope: scope}
	}
}

// WithLogger sets the logger the server writes its own messages to, such as
// the errors that [WithMaskErrorDetails] hides from clients. The default is
// [slog.Default].
func WithLogger(logger *slog.Logger) ServerOption {
	return func(c *serverConfig) { c.logger = logger }
}

// WithEnv sets the function the server reads environment variables with.
// The default is [os.Getenv]. Tests use it to set variables without
// changing the process environment. A variable getenv returns empty counts
// as unset.
func WithEnv(getenv func(string) string) ServerOption {
	return func(c *serverConfig) {
		c.env = getenv
		c.lookupEnv = func(key string) (string, bool) {
			value := getenv(key)
			return value, value != ""
		}
	}
}

// WithAuth makes the server require a bearer token on HTTP, which provider
// verifies, as Python FastMCP's FastMCP(auth=...) does. [Server.Handler]
// and [Server.Run] apply it as if given [Auth], and an Auth handler option
// replaces it. Over stdio there is no bearer token, and it does nothing.
func WithAuth(provider AuthProvider) ServerOption {
	return func(c *serverConfig) { c.auth = provider }
}

// A ToolOption configures a tool.
type ToolOption interface{ applyTool(*toolConfig) }

// A ResourceOption configures a resource or a resource template.
type ResourceOption interface{ applyResource(*resourceConfig) }

// A PromptOption configures a prompt.
type PromptOption interface{ applyPrompt(*promptConfig) }

// A ComponentOption configures a tool, a resource, a resource template, or
// a prompt.
type ComponentOption func(*componentConfig)

// componentConfig holds the fields that every kind of component has. The
// three config structs keep their own copies so that each reads as one flat
// list of fields.
type componentConfig struct {
	description, title string
	tags               []string
	meta               map[string]any
}

func (o ComponentOption) applyTool(c *toolConfig) {
	cc := componentConfig{c.description, c.title, c.tags, c.meta}
	o(&cc)
	c.description, c.title, c.tags, c.meta = cc.description, cc.title, cc.tags, cc.meta
}

func (o ComponentOption) applyResource(c *resourceConfig) {
	cc := componentConfig{c.description, c.title, c.tags, c.meta}
	o(&cc)
	c.description, c.title, c.tags, c.meta = cc.description, cc.title, cc.tags, cc.meta
}

func (o ComponentOption) applyPrompt(c *promptConfig) {
	cc := componentConfig{c.description, c.title, c.tags, c.meta}
	o(&cc)
	c.description, c.title, c.tags, c.meta = cc.description, cc.title, cc.tags, cc.meta
}

// Description sets the description that clients and models read.
func Description(description string) ComponentOption {
	return func(c *componentConfig) { c.description = description }
}

// Title sets the human-readable name that clients show.
func Title(title string) ComponentOption {
	return func(c *componentConfig) { c.title = title }
}

// Tags adds tags, which clients see in _meta.fastmcp.tags.
func Tags(tags ...string) ComponentOption {
	return func(c *componentConfig) { c.tags = append(c.tags, tags...) }
}

// Meta adds entries to the component's _meta. A later entry with the same
// key replaces an earlier one.
func Meta(meta map[string]any) ComponentOption {
	return func(c *componentConfig) {
		if c.meta == nil {
			c.meta = map[string]any{}
		}
		maps.Copy(c.meta, meta)
	}
}

type toolOption func(*toolConfig)

func (o toolOption) applyTool(c *toolConfig) { o(c) }

// ReadOnly marks a tool as one that does not change its environment, by
// setting readOnlyHint in its annotations.
func ReadOnly() ToolOption {
	return toolOption(func(c *toolConfig) {
		if c.annotations == nil {
			c.annotations = &mcp.ToolAnnotations{}
		}
		c.annotations.ReadOnlyHint = true
	})
}

// ToolAnnotations sets every annotation of a tool, replacing any that
// [ReadOnly] set before it.
func ToolAnnotations(annotations mcp.ToolAnnotations) ToolOption {
	return toolOption(func(c *toolConfig) {
		// Each config gets its own copy, because ReadOnly changes it in
		// place and an option value can be applied to several tools.
		copied := annotations
		c.annotations = &copied
		c.explicitFalse = falseHints{}
	})
}

// ReadOnlyHint sets readOnlyHint in the tool's annotations to v. Unlike
// setting the field of [ToolAnnotations], false counts as set, so
// [Server.Manifest] shows false where Python FastMCP shows it, and null
// for a hint nobody set.
func ReadOnlyHint(v bool) ToolOption {
	return toolOption(func(c *toolConfig) {
		if c.annotations == nil {
			c.annotations = &mcp.ToolAnnotations{}
		}
		c.annotations.ReadOnlyHint = v
		c.explicitFalse.readOnly = !v
	})
}

// IdempotentHint sets idempotentHint in the tool's annotations to v, and
// counts false as set, as [ReadOnlyHint] does.
func IdempotentHint(v bool) ToolOption {
	return toolOption(func(c *toolConfig) {
		if c.annotations == nil {
			c.annotations = &mcp.ToolAnnotations{}
		}
		c.annotations.IdempotentHint = v
		c.explicitFalse.idempotent = !v
	})
}

// InputSchema replaces the input schema that is built from the tool's
// argument type.
func InputSchema(schema *jsonschema.Schema) ToolOption {
	return toolOption(func(c *toolConfig) { c.inputSchema = schema })
}

// OutputSchema replaces the output schema that is built from the tool's
// result type.
func OutputSchema(schema *jsonschema.Schema) ToolOption {
	return toolOption(func(c *toolConfig) { c.outputSchema = schema })
}

// UI links a tool to the app resource at uri, by setting
// _meta.ui.resourceUri.
func UI(uri string) ToolOption {
	return toolOption(func(c *toolConfig) { c.ui = uri })
}

type resourceOption func(*resourceConfig)

func (o resourceOption) applyResource(c *resourceConfig) { o(c) }

// MIMEType sets the MIME type of a resource's contents.
func MIMEType(mimeType string) ResourceOption {
	return resourceOption(func(c *resourceConfig) { c.mimeType = mimeType })
}

// Name sets the name that clients see for a resource or a resource
// template, which Python FastMCP takes from the function or its name
// argument. The default is the URI or URI template.
func Name(name string) ResourceOption {
	return resourceOption(func(c *resourceConfig) { c.name = name })
}

// ExemptParams turns off the path traversal screen for the named template
// variables, so their values may contain "..", start with "/", or name a
// drive.
func ExemptParams(names ...string) ResourceOption {
	return resourceOption(func(c *resourceConfig) { c.exempt = append(c.exempt, names...) })
}

type toolConfig struct {
	description, title string
	tags               []string
	meta               map[string]any
	annotations        *mcp.ToolAnnotations
	inputSchema        *jsonschema.Schema
	outputSchema       *jsonschema.Schema
	ui                 string
	// explicitFalse records the hints that were set to false on purpose.
	explicitFalse falseHints
	metadata
	auth []AuthCheck
}

type resourceConfig struct {
	description, title, mimeType string
	name                         string
	tags                         []string
	meta                         map[string]any
	exempt                       []string
	completers                   map[string]CompleteFunc
	metadata
	auth []AuthCheck
}

type promptConfig struct {
	description, title string
	tags               []string
	meta               map[string]any
	completers         map[string]CompleteFunc
	metadata
	auth []AuthCheck
}

func newToolConfig(opts []ToolOption) toolConfig {
	var c toolConfig
	for _, o := range opts {
		o.applyTool(&c)
	}
	return c
}

func newResourceConfig(opts []ResourceOption) resourceConfig {
	var c resourceConfig
	for _, o := range opts {
		o.applyResource(&c)
	}
	return c
}

func newPromptConfig(opts []PromptOption) promptConfig {
	var c promptConfig
	for _, o := range opts {
		o.applyPrompt(&c)
	}
	return c
}

// wireMeta returns the tool's _meta: its Meta entries, plus fastmcp.tags
// and the ui entries of App and UI when they are set.
func (c toolConfig) wireMeta() mcp.Meta {
	return withApp(wireMeta(c.meta, c.tags), c.app, c.ui)
}

// wireMeta returns the resource's _meta: its Meta entries, plus
// fastmcp.tags and the ui entries of App.
func (c resourceConfig) wireMeta() mcp.Meta {
	return withApp(wireMeta(c.meta, c.tags), c.app, "")
}

// wireMeta returns the prompt's _meta: its Meta entries, plus fastmcp.tags.
func (c promptConfig) wireMeta() mcp.Meta { return wireMeta(c.meta, c.tags) }

// Python FastMCP lists tags as a sorted set and sends [] for an empty set.
func wireMeta(meta map[string]any, tags []string) mcp.Meta {
	// Visibility and auth checks can depend on tags set through Meta.
	if len(tags) == 0 {
		tags = ComponentTags(meta)
	}
	sorted := append([]string{}, tags...)
	slices.Sort(sorted)
	return withNested(maps.Clone(meta), "fastmcp", "tags", slices.Compact(sorted))
}

// withNested sets meta[outer][inner], keeping the other keys of an
// existing meta[outer] map. A meta[outer] that is not a map is replaced.
func withNested(meta mcp.Meta, outer, inner string, value any) mcp.Meta {
	if meta == nil {
		meta = mcp.Meta{}
	}
	nested := map[string]any{}
	maps.Copy(nested, metaFields(meta[outer]))
	nested[inner] = value
	meta[outer] = nested
	return meta
}

// A namespace can come from the SDK as mcp.Meta or from JSON as a plain map.
func metaFields(value any) map[string]any {
	if meta, ok := value.(mcp.Meta); ok {
		return meta
	}
	fields, _ := value.(map[string]any)
	return fields
}
