package openapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A ComponentType is the kind of MCP component an operation becomes.
type ComponentType int

const (
	// Tool makes the operation a tool, which is the default.
	Tool ComponentType = iota
	// Resource makes the operation a fixed resource at resource://<name>.
	Resource
	// ResourceTemplate makes the operation a resource template whose
	// variables are the operation's path parameters.
	ResourceTemplate
	// Exclude leaves the operation out.
	Exclude
)

// A RouteMap decides the kind of component for the operations it
// matches. An operation matches when its method is one of Methods, its
// path matches Pattern, and it has every tag in Tags; an empty field
// matches every operation. The first route map that matches decides, and
// an operation no route map matches becomes a tool.
type RouteMap struct {
	// Methods are HTTP methods in upper case, such as "GET".
	Methods []string
	// Pattern is matched against the path template, such as
	// "/users/{id}", anywhere in it, as Python's re.search matches.
	Pattern *regexp.Regexp
	// Tags must all be among the operation's tags.
	Tags []string
	// Type is the kind of component the operation becomes.
	Type ComponentType
	// ComponentTags are added to the component's tags.
	ComponentTags []string
}

// matches reports whether m matches r.
func (m RouteMap) matches(r Route) bool {
	if len(m.Methods) > 0 && !slices.Contains(m.Methods, r.Method) {
		return false
	}
	if m.Pattern != nil && !m.Pattern.MatchString(r.Path) {
		return false
	}
	for _, t := range m.Tags {
		if !slices.Contains(r.Tags, t) {
			return false
		}
	}
	return true
}

// A Component is what [WithComponentFunc] may change about a component
// before the provider serves it.
type Component struct {
	// Type is the kind of component. Changing it has no effect.
	Type ComponentType
	// Name is the tool's name, or the resource's or template's name.
	Name string
	// Title is the name a client shows.
	Title string
	// Description is what clients and models read.
	Description string
	// Tags are sent in _meta.fastmcp.tags.
	Tags []string
	// Meta holds other _meta entries.
	Meta map[string]any
	// Annotations are a tool's annotations; resources ignore them.
	Annotations *mcp.ToolAnnotations
	// MIMEType is a resource's or template's MIME type; tools ignore it.
	MIMEType string
}

// An Option configures [NewProvider] and [New].
type Option func(*config)

type config struct {
	baseURL       string
	useServerURL  bool
	client        *http.Client
	timeout       time.Duration
	maxResponse   int64
	routeMaps     []RouteMap
	routeMapFunc  func(Route, ComponentType) ComponentType
	componentFunc func(Route, *Component)
	names         map[string]string
	tags          []string
	permissive    bool
	forward       bool
	forwardOnly   []string
	serverOptions []fastmcp.ServerOption
}

// DefaultTimeout is how long a call to the API may take, unless
// [WithTimeout] sets another limit. It is the timeout of the HTTP client
// Python FastMCP creates.
const DefaultTimeout = 30 * time.Second

// DefaultMaxResponseSize bounds the body of an API response, unless
// [WithMaxResponseSize] sets another bound: 1 MiB, the size of a message
// the proxy accepts from its backend.
const DefaultMaxResponseSize = 1 << 20

// WithBaseURL sets the URL every operation's path is appended to, such as
// "https://api.example.com/v1". A provider needs a base URL, from this
// option or from [WithServerURL].
func WithBaseURL(baseURL string) Option {
	return func(c *config) { c.baseURL = baseURL }
}

// WithServerURL takes the base URL from the first entry of the document's
// servers list, with each variable set to its default, as Python FastMCP
// does when it is given no HTTP client. Use it only for a document you
// trust: whoever controls the document chooses where the provider sends
// its requests, and the headers it forwards. [WithBaseURL] takes
// precedence.
func WithServerURL() Option {
	return func(c *config) { c.useServerURL = true }
}

// WithHTTPClient sets the HTTP client that calls the API, for its
// transport, cookie jar, and redirect policy. A redirect to another
// origin is never followed, whatever the client's policy, so a response
// cannot send the forwarded headers somewhere else. The default client
// follows no redirect, as Python's httpx client does not.
func WithHTTPClient(client *http.Client) Option {
	return func(c *config) { c.client = client }
}

// WithTimeout limits how long one call to the API may take, from sending
// the request to reading the whole response. The default is
// [DefaultTimeout]. A call that runs out of time answers "Upstream request
// timed out, please retry", as Python FastMCP answers.
func WithTimeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// WithMaxResponseSize bounds the body of an API response, in bytes; a
// larger response fails the call. The default is [DefaultMaxResponseSize].
// Python FastMCP sets no bound.
func WithMaxResponseSize(n int64) Option {
	return func(c *config) { c.maxResponse = n }
}

// WithRouteMaps sets the route maps that decide each operation's kind of
// component, tried in order before the default, which makes every
// operation a tool.
func WithRouteMaps(maps ...RouteMap) Option {
	return func(c *config) { c.routeMaps = append(c.routeMaps, maps...) }
}

// WithRouteMapFunc sets a function that decides each operation's kind of
// component after the route maps have: it receives the route and the
// kind the route maps chose, and returns the kind to use.
func WithRouteMapFunc(fn func(Route, ComponentType) ComponentType) Option {
	return func(c *config) { c.routeMapFunc = fn }
}

// WithComponentFunc sets a function that may change each component, such
// as its description or tags, before the provider serves it.
func WithComponentFunc(fn func(Route, *Component)) Option {
	return func(c *config) { c.componentFunc = fn }
}

// WithNames names the components of the operations with the given
// operationIds. A name is slugified and cut to 56 characters like a
// default name. An operation without one is named for its operationId,
// up to any "__", or else its summary, or else its method and path.
func WithNames(names map[string]string) Option {
	return func(c *config) { c.names = names }
}

// WithTags adds tags to every component.
func WithTags(tags ...string) Option {
	return func(c *config) { c.tags = append(c.tags, tags...) }
}

// WithoutOutputValidation makes each tool advertise an output schema that
// accepts any object, in place of the one the document declares, for an
// API whose responses do not match its document. A tool whose result is
// not an object still wraps it under "result".
func WithoutOutputValidation() Option {
	return func(c *config) { c.permissive = true }
}

// WithForwardedHeaders forwards only the named headers of the MCP request
// to the API, of those [fastmcp.Headers] returns. By default every header
// that fastmcp.Headers returns is forwarded, except Accept-Encoding and
// the Mcp- headers. The upstream HTTP transport negotiates compression.
// fastmcp.Headers never returns Authorization or Cookie, so naming them
// does not forward them. A header the request already sets, such as a
// header parameter, is not replaced.
func WithForwardedHeaders(names ...string) Option {
	return func(c *config) {
		c.forward = true
		c.forwardOnly = append([]string{}, names...)
	}
}

// WithoutForwardedHeaders forwards no header of the MCP request to the
// API.
func WithoutForwardedHeaders() Option {
	return func(c *config) { c.forward, c.forwardOnly = false, nil }
}

// WithServerOptions sets the options of the server [New] builds.
func WithServerOptions(opts ...fastmcp.ServerOption) Option {
	return func(c *config) { c.serverOptions = append(c.serverOptions, opts...) }
}

// New returns a server named name that serves the operations of doc, an
// OpenAPI 3.0 or 3.1 document as JSON, through the provider [NewProvider]
// returns. It is Python FastMCP's FastMCP.from_openapi.
func New(name string, doc []byte, opts ...Option) (*fastmcp.Server, error) {
	p, err := NewProvider(doc, opts...)
	if err != nil {
		return nil, err
	}
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	s := fastmcp.New(name, cfg.serverOptions...)
	s.AddProvider(p)
	return s, nil
}

// NewProvider returns a provider that serves each operation of doc, an
// OpenAPI 3.0 or 3.1 document as JSON, as a tool, a resource, or a
// resource template, and calls the API when a client uses one. It is
// Python FastMCP's OpenAPIProvider, and it builds the same components
// from the same document.
//
// It returns an error when doc is not an OpenAPI 3 document, refers to
// anything outside itself, or gives no base URL as the options require.
func NewProvider(doc []byte, opts ...Option) (fastmcp.Provider, error) {
	cfg := config{timeout: DefaultTimeout, maxResponse: DefaultMaxResponseSize, forward: true}
	for _, o := range opts {
		o(&cfg)
	}
	d, err := parseDocument(doc)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	base, err := cfg.base(d)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	routes, err := d.routes()
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	return newProvider(cfg, base, routes), nil
}

// base returns the base URL the options choose.
func (c config) base(d *document) (string, error) {
	raw := c.baseURL
	if raw == "" && c.useServerURL {
		raw = d.serverURL()
	}
	if raw == "" {
		return "", errors.New("no base URL: pass WithBaseURL, or WithServerURL to use the document's first server")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("the base URL %q is not an absolute http or https URL", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

// serverURL returns the URL of the document's first server, with each
// variable replaced by its default, or "".
func (d *document) serverURL() string {
	servers, _ := d.root.list("servers")
	if len(servers) == 0 {
		return ""
	}
	server, _ := servers[0].(*object)
	raw, _ := server.str("url")
	variables, _ := server.obj("variables")
	for _, name := range variables.keyList() {
		v, _ := variables.get(name).(*object)
		def, _ := v.str("default")
		raw = strings.ReplaceAll(raw, "{"+name+"}", def)
	}
	return raw
}
