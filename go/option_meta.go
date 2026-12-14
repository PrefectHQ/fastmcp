package fastmcp

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// metadata holds the optional fields of a component beyond those every
// component has. Each config struct embeds one, and the options below fill
// the fields that apply to its kind of component.
type metadata struct {
	icons               []mcp.Icon
	resourceAnnotations *mcp.Annotations
	size                int64
	cache               *mcp.Cacheable
	app                 *AppConfig
	// timeout limits a tool call, and timeoutSet tells a zero limit from
	// none.
	timeout    time.Duration
	timeoutSet bool
}

// A MetadataOption sets a field that tools, resources, resource templates,
// and prompts all have.
type MetadataOption struct{ apply func(*metadata) }

func (o MetadataOption) applyTool(c *toolConfig)         { o.apply(&c.metadata) }
func (o MetadataOption) applyResource(c *resourceConfig) { o.apply(&c.metadata) }
func (o MetadataOption) applyPrompt(c *promptConfig)     { o.apply(&c.metadata) }

// Icons sets the icons that clients show beside the component, replacing
// any set before. Each icon names an image by URL or data URI.
func Icons(icons ...mcp.Icon) MetadataOption {
	return MetadataOption{func(m *metadata) { m.icons = slices.Clone(icons) }}
}

// A toolMetadataOption sets a field only tools have.
type toolMetadataOption func(*metadata)

func (o toolMetadataOption) applyTool(c *toolConfig) { o(&c.metadata) }

// Timeout limits how long a tool call may run. It is Python FastMCP's
// timeout, with one difference in when the call answers: Python waits
// for a sync tool's worker thread to return before it answers, and Go
// answers at the limit, because it cannot stop a goroutine and a handler
// that ignores its context would otherwise hold the call forever.
//
// The limit starts when the arguments have passed validation, and it
// covers the handler only. The handler runs on its own goroutine. At the
// limit its context is cancelled with [context.DeadlineExceeded], and the
// call answers at once with a tool error that reads "Tool 'name'
// execution timed out after 1.5s", as Python's does, which
// [WithMaskErrorDetails] hides like any other handler error. Middleware
// sees an error that matches [ErrToolTimeout] and not
// [context.DeadlineExceeded], so a retry middleware does not start a second
// copy of a handler that may still be running.
//
// A handler that ignores its context keeps running after the call has
// answered, and Go cannot stop it, so it holds its goroutine and
// whatever it references until it returns. [Server.Shutdown] does not wait
// for it. Its result or error is dropped, its panic is logged and
// recovered, its progress notifications and log records are dropped, and a
// push on the request's stream fails. A cancellation from the caller is not
// a timeout. AddTool panics when d is not positive.
func Timeout(d time.Duration) ToolOption {
	return toolMetadataOption(func(m *metadata) { m.timeout, m.timeoutSet = d, true })
}

// checkTimeout returns an error when the tool's timeout cannot be used.
func (m metadata) checkTimeout() error {
	if m.timeoutSet && m.timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	return nil
}

// A resourceMetadataOption sets a field only resources and templates have.
type resourceMetadataOption func(*metadata)

func (o resourceMetadataOption) applyResource(c *resourceConfig) { o(&c.metadata) }

// ResourceAnnotations sets the annotations that tell a client who a
// resource is for, how important it is, and when it last changed.
func ResourceAnnotations(annotations mcp.Annotations) ResourceOption {
	return resourceMetadataOption(func(m *metadata) {
		copied := annotations
		copied.Audience = slices.Clone(annotations.Audience)
		m.resourceAnnotations = &copied
	})
}

// Size sets the size in bytes of a resource's contents, which a host can
// show or use to estimate how much context a read costs. It applies to
// fixed resources only; a template has no one size.
func Size(bytes int64) ResourceOption {
	return resourceMetadataOption(func(m *metadata) { m.size = bytes })
}

// CacheHint sets how long a client may keep each read of the resource, and
// who may keep it: scope is "public" or "private". A TTL of zero marks the
// read as stale at once. A handler that returns an [*mcp.ReadResourceResult]
// can set TTLMs or CacheScope on it, which replaces the hint for that read.
// A handler that wants a TTL of zero with the default scope sets
// CacheScope to "public", because zero alone is read as not set. Either replaces [WithCache], which sets the default for every
// read. Registering panics when ttl is negative or the scope is neither
// "public" nor "private".
func CacheHint(ttl time.Duration, scope string) ResourceOption {
	return resourceMetadataOption(func(m *metadata) {
		m.cache = &mcp.Cacheable{TTLMs: int(ttl.Milliseconds()), CacheScope: scope}
		if ttl < 0 {
			m.cache.TTLMs = -1
		}
	})
}

// checkCache returns an error when the hint is not one clients can use.
func (m metadata) checkCache() error {
	switch {
	case m.cache == nil:
		return nil
	case m.cache.TTLMs < 0:
		return errors.New("cache hint has a negative TTL")
	case m.cache.CacheScope != "public" && m.cache.CacheScope != "private":
		return fmt.Errorf("cache scope %q must be \"public\" or \"private\"", m.cache.CacheScope)
	}
	return nil
}

// A serverDisplay is what clients see about the server in the discover
// result, beyond its name and version.
type serverDisplay struct {
	title, description, websiteURL string
	icons                          []mcp.Icon
}

// WithTitle sets the human-readable name that clients show for the server.
func WithTitle(title string) ServerOption {
	return func(c *serverConfig) { c.display.title = title }
}

// WithDescription sets the short description of the server that clients
// show. [WithInstructions] is the text that tells a model how to use it.
func WithDescription(description string) ServerOption {
	return func(c *serverConfig) { c.display.description = description }
}

// WithWebsiteURL sets the address of the server's website.
func WithWebsiteURL(url string) ServerOption {
	return func(c *serverConfig) { c.display.websiteURL = url }
}

// WithIcons sets the icons that clients show for the server.
func WithIcons(icons ...mcp.Icon) ServerOption {
	return func(c *serverConfig) { c.display.icons = slices.Clone(icons) }
}

// ComponentTags returns the tags of a component, given its _meta. The
// server stores tags at _meta.fastmcp.tags as a []string, and a list that
// went through JSON, such as the tools a proxy fetched, holds them as a
// []any. ComponentTags reads both, skips an entry that is not a string,
// and returns nil when the component has no tags.
func ComponentTags(meta mcp.Meta) []string {
	return componentStrings(meta, "tags")
}

// Middleware may have round-tripped metadata through JSON, which turns
// a slice of strings into a slice of interface values.
func componentStrings(meta mcp.Meta, key string) []string {
	ns := metaFields(meta["fastmcp"])
	switch tags := ns[key].(type) {
	case []string:
		return append([]string(nil), tags...)
	case []any:
		var out []string
		for _, tag := range tags {
			if s, ok := tag.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// HasTag reports whether the component with this _meta has the tag.
func HasTag(meta mcp.Meta, tag string) bool {
	return slices.Contains(ComponentTags(meta), tag)
}
