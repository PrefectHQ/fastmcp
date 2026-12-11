package fastmcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MIMETypeApp is the MIME type of an MCP Apps UI resource, the HTML page
// that a tool links to with [UI].
const MIMETypeApp = "text/html;profile=mcp-app"

// AddResource registers a resource at uri, whose contents fn returns. The
// URI is also the resource's name, unless [Name] sets another. A resource registered at a URI that is
// already registered replaces the earlier one, and the server logs a
// warning, unless [WithOnDuplicate] says otherwise.
//
// Out decides what the client reads. A string is text, with MIME type
// text/plain. A []byte is a blob, with MIME type application/octet-stream.
// An [*mcp.ReadResourceResult] is sent as it is, and must not set
// RequestState; use SetState to keep values across rounds. Any other type
// is sent as its JSON encoding, with MIME type application/json. [MIMEType]
// replaces the default MIME type.
//
// A handler error that wraps [ErrNotFound] answers the read with the
// protocol's resource-not-found error. Any other error is a JSON-RPC
// error, whose message [WithMaskErrorDetails] hides unless the error wraps
// an [*Error]. A panic in fn is such an error too, and the server logs it
// with its stack.
//
// AddResource panics when [App] sets ResourceURI or Visibility, or when
// [CacheHint] has a negative TTL or a scope other than "public" and
// "private".
func AddResource[Out any](s *Server, uri string,
	fn func(context.Context) (Out, error), opts ...ResourceOption,
) {
	cfg := newResourceConfig(opts)
	if len(cfg.completers) > 0 {
		panic(fmt.Sprintf("fastmcp: resource %q has no parameters to complete; use a resource template", uri))
	}
	cfg.mustBeValid("resource", uri)
	convert, mimeType := contentsFor[Out](uri, cfg.mimeType)
	resource := &mcp.Resource{
		URI:         uri,
		Name:        cmp.Or(cfg.name, uri),
		Title:       cfg.title,
		Description: cfg.description,
		MIMEType:    mimeType,
		Meta:        cfg.wireMeta(),
		Annotations: cfg.resourceAnnotations,
		Size:        cfg.size,
		Icons:       cfg.icons,
	}
	read := func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return readResource(ctx, s, req, mimeType, cfg.cache, convert, fn)
	}
	// Held until the component is registered, so that two adds of one key
	// cannot both pass admit.
	s.adding.Lock()
	defer s.adding.Unlock()
	if v := ComponentVersion(resource.Meta); v != "" {
		if s.versioned.add("resource", uri, &versionEntry{version: v, def: resource, checks: cfg.auth, read: s.versionRead(read, mimeType)}) {
			s.changed("resource")
		}
		return
	}
	if !s.admit("resource", uri) {
		return
	}
	s.register("resource", uri)
	// Deferred, so subscribers hear of the change once the SDK has it.
	defer s.changed("resource")
	defer s.authorizeComponent("resource", uri, cfg.auth, resource)()
	s.mcp.AddResource(resource, read)
}

// toContents turns a handler's value into resource contents.
type toContents[Out any] func(v Out, uri, mimeType string) (*mcp.ReadResourceResult, error)

// contentsFor picks the conversion for Out once, at registration,
// and returns it with the MIME type that clients see: the one from the
// MIMEType option, or else [MIMETypeApp] for a ui:// URI, or else the
// default for Out.
func contentsFor[Out any](uri, mimeType string) (toContents[Out], string) {
	var zero Out
	var convert toContents[Out]
	var fallback string
	switch any(zero).(type) {
	case string:
		fallback = "text/plain"
		convert = func(v Out, uri, mimeType string) (*mcp.ReadResourceResult, error) {
			text, _ := any(v).(string)
			return contents(&mcp.ResourceContents{URI: uri, MIMEType: mimeType, Text: text}), nil
		}
	case []byte:
		fallback = "application/octet-stream"
		convert = func(v Out, uri, mimeType string) (*mcp.ReadResourceResult, error) {
			blob, _ := any(v).([]byte)
			return contents(&mcp.ResourceContents{URI: uri, MIMEType: mimeType, Blob: blob}), nil
		}
	case *mcp.ReadResourceResult:
		convert = func(v Out, _, _ string) (*mcp.ReadResourceResult, error) {
			res, _ := any(v).(*mcp.ReadResourceResult)
			if res != nil && res.RequestState != "" {
				return nil, errRawRequestState
			}
			return res, nil
		}
	default:
		fallback = "application/json"
		convert = func(v Out, uri, mimeType string) (*mcp.ReadResourceResult, error) {
			text, err := json.Marshal(v)
			if err != nil {
				return nil, err
			}
			return contents(&mcp.ResourceContents{URI: uri, MIMEType: mimeType, Text: string(text)}), nil
		}
	}
	if mimeType == "" {
		mimeType = fallback
		if isAppURI(uri) {
			mimeType = MIMETypeApp
		}
	}
	return convert, mimeType
}

func contents(c *mcp.ResourceContents) *mcp.ReadResourceResult {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{c}}
}

// errRawRequestState refuses a raw result that sets RequestState, because
// every requestState the server sends must be sealed.
var errRawRequestState = errors.New("fastmcp: a handler result set RequestState; use fastmcp.SetState to keep values across rounds")

// readResource runs one round of a resource handler, for fixed resources
// and templates alike.
func readResource[Out any](ctx context.Context, s *Server, req *mcp.ReadResourceRequest, mimeType string,
	hint *mcp.Cacheable, convert toContents[Out], fn func(context.Context) (Out, error),
) (*mcp.ReadResourceResult, error) {
	uri := req.Params.URI
	b := binding{Method: "resources/read", Name: uri}
	ctx, r, err := begin(ctx, s, req, b, req.Params.InputResponses, req.Params.RequestState)
	if err != nil {
		return nil, err
	}
	res, err := protect(r, func() (*mcp.ReadResourceResult, error) {
		out, fnErr := fn(ctx)
		if fnErr != nil {
			return nil, fnErr
		}
		return convert(out, uri, mimeType)
	})
	requests, state, err := r.finish(err)
	if err != nil {
		return nil, err
	}
	if state != "" {
		return &mcp.ReadResourceResult{InputRequests: requests, RequestState: state}, nil
	}
	applyHint(res, hint)
	return res, nil
}

// applyHint gives res the resource's cache hint, unless the handler set a
// TTL or a scope on the result itself.
func applyHint(res *mcp.ReadResourceResult, hint *mcp.Cacheable) {
	if hint == nil || res == nil || res.CacheScope != "" || res.TTLMs != 0 {
		return
	}
	res.Cacheable = *hint
}

// mustBeValid panics when the resource options contradict each other.
func (c resourceConfig) mustBeValid(kind, key string) {
	if err := cmp.Or(c.validateApp(), c.checkCache()); err != nil {
		panic(fmt.Sprintf("fastmcp: %s %q: %v", kind, key, err))
	}
}

// isAppURI reports whether uri is in the ui:// scheme, which names an MCP
// App resource. Schemes are case-insensitive.
func isAppURI(uri string) bool {
	return len(uri) >= len("ui://") && strings.EqualFold(uri[:len("ui://")], "ui://")
}
