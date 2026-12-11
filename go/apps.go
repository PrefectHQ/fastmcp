package fastmcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An AppVisibility names an audience of an MCP Apps tool.
type AppVisibility string

const (
	// VisibleToModel means the tool is for the model to call.
	VisibleToModel AppVisibility = "model"
	// VisibleToApp means the tool is for the app's own page to call.
	VisibleToApp AppVisibility = "app"
)

// An AppConfig is the typed form of _meta.ui, which configures how a tool
// or a resource takes part in the MCP Apps extension. Python FastMCP calls
// it AppConfig too. Set it with [App].
//
// Every field is optional, and only the fields you set are sent. On a tool,
// ResourceURI names the page to show and Visibility says who calls the
// tool. On a resource, which is the page itself, both must be left unset.
type AppConfig struct {
	// ResourceURI is the ui:// URI of the page a host shows for the tool.
	// Tools only.
	ResourceURI string `json:"resourceUri,omitempty"`
	// Visibility declares the intended audience: the model, the app, or
	// both. It is a declaration for the host to apply, not access control;
	// a direct tools/call still reaches the tool. Tools only.
	Visibility []AppVisibility `json:"visibility,omitempty"`
	// CSP lists the origins the page may contact or load from.
	CSP *AppCSP `json:"csp,omitempty"`
	// Permissions asks the host to grant sandbox features to the page.
	Permissions *AppPermissions `json:"permissions,omitempty"`
	// Domain is the dedicated origin the host serves the page from.
	Domain string `json:"domain,omitempty"`
	// PrefersBorder says whether the page wants a visible border. A nil
	// value leaves the choice to the host.
	PrefersBorder *bool `json:"prefersBorder,omitempty"`
	// Extra holds keys that this type has no field for, which a newer
	// version of the extension may define. A key that a field also sets is
	// ignored.
	Extra map[string]any `json:"-"`
}

// An AppCSP is the Content Security Policy of an app: the origins its
// sandboxed frame may use. A host builds the policy header from it.
type AppCSP struct {
	// ConnectDomains are the origins for fetch, XHR, and WebSocket
	// (connect-src).
	ConnectDomains []string `json:"connectDomains,omitempty"`
	// ResourceDomains are the origins for scripts, images, styles, and
	// fonts.
	ResourceDomains []string `json:"resourceDomains,omitempty"`
	// FrameDomains are the origins for nested frames (frame-src).
	FrameDomains []string `json:"frameDomains,omitempty"`
	// BaseURIDomains are the allowed base URIs of the document (base-uri).
	BaseURIDomains []string `json:"baseUriDomains,omitempty"`
	// Extra holds keys that this type has no field for.
	Extra map[string]any `json:"-"`
}

// AppPermissions asks the host to grant browser features to an app's
// sandboxed frame. A host may refuse, so an app checks for the feature
// before it uses it.
type AppPermissions struct {
	Camera         bool
	Microphone     bool
	Geolocation    bool
	ClipboardWrite bool
	// Extra holds keys that this type has no field for.
	Extra map[string]any
}

// MarshalJSON writes each requested feature as an empty object, which is
// how the extension asks for one.
func (p AppPermissions) MarshalJSON() ([]byte, error) {
	out := maps.Clone(p.Extra)
	if out == nil {
		out = map[string]any{}
	}
	for key, on := range map[string]bool{
		"camera": p.Camera, "microphone": p.Microphone,
		"geolocation": p.Geolocation, "clipboardWrite": p.ClipboardWrite,
	} {
		if on {
			out[key] = map[string]any{}
		}
	}
	return json.Marshal(out)
}

// MarshalJSON writes the fields and then Extra.
func (c AppConfig) MarshalJSON() ([]byte, error) {
	return marshalWithExtra(appConfigFields(c), c.Extra)
}

// MarshalJSON writes the fields and then Extra.
func (c AppCSP) MarshalJSON() ([]byte, error) { return marshalWithExtra(appCSPFields(c), c.Extra) }

// The field types have no MarshalJSON, so that marshaling them does not
// call back into the methods above.
type (
	appConfigFields AppConfig
	appCSPFields    AppCSP
)

func marshalWithExtra(fields any, extra map[string]any) ([]byte, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	for key, value := range extra {
		if _, set := out[key]; !set {
			out[key] = value
		}
	}
	return json.Marshal(out)
}

// toMeta returns the _meta.ui value for c.
func (c AppConfig) toMeta() map[string]any {
	raw, _ := json.Marshal(c)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// An AppOption configures how a tool or a resource takes part in MCP Apps.
type AppOption struct{ app AppConfig }

// App sets the component's _meta.ui from config. On a tool, [UI] sets only
// the page, and an App option sets everything, including the page; when
// both are given, UI's page wins. Registering panics when the page is not a
// ui:// URI, when a visibility is neither [VisibleToModel] nor
// [VisibleToApp], or when a resource sets ResourceURI or Visibility.
func App(config AppConfig) AppOption { return AppOption{config} }

func (o AppOption) applyTool(c *toolConfig)         { c.app = &o.app }
func (o AppOption) applyResource(c *resourceConfig) { c.app = &o.app }

// validateApp checks the app settings of a tool, whose page may also come
// from [UI].
func (c toolConfig) validateApp() error {
	uri := c.ui
	if uri == "" && c.app != nil {
		uri = c.app.ResourceURI
	}
	if uri != "" && !isAppURI(uri) {
		return fmt.Errorf("app page %q must use the ui:// scheme", uri)
	}
	if c.app == nil {
		return nil
	}
	return validateVisibility(c.app.Visibility)
}

// validateApp checks the app settings of a resource or template, which is
// the page itself.
func (c resourceConfig) validateApp() error {
	switch {
	case c.app == nil:
		return nil
	case c.app.ResourceURI != "":
		return errors.New("an app resource cannot set ResourceURI; the resource is the page, and a tool names it with UI")
	case len(c.app.Visibility) > 0:
		return errors.New("an app resource cannot set Visibility; it applies to tools")
	}
	return nil
}

func validateVisibility(v []AppVisibility) error {
	for _, audience := range v {
		if audience != VisibleToModel && audience != VisibleToApp {
			return fmt.Errorf("app visibility %q must be %q or %q", audience, VisibleToModel, VisibleToApp)
		}
	}
	return nil
}

// ModelVisible reports whether a component with this _meta belongs on a
// surface the model reads directly, such as a search result or a tool
// catalog. A component whose _meta.ui.visibility leaves out "model" is for
// the app's page only. Without a visibility, a component is visible. This
// is audience filtering, not authorization: a direct call still reaches
// the component.
//
// It reads both forms of the visibility list, a []AppVisibility or
// []string set in this process and a []any decoded from JSON.
func ModelVisible(meta mcp.Meta) bool {
	ui, ok := meta["ui"].(map[string]any)
	if !ok {
		return true
	}
	switch v := ui["visibility"].(type) {
	case []AppVisibility:
		return slices.Contains(v, VisibleToModel)
	case []string:
		return slices.Contains(v, string(VisibleToModel))
	case []any:
		return slices.Contains(v, any(string(VisibleToModel)))
	}
	return true
}

// CheckAppLinks returns an error naming every tool that links to a page
// that no fixed resource of this server serves. A host fetches the page
// when it first shows the tool, so a missing page shows up late and far
// from the cause. It looks at what was registered with [AddResource], not
// at templates or providers, which can serve a page it cannot see; a
// server that serves pages that way should not call it. It returns nil when
// every link resolves.
func (s *Server) CheckAppLinks() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for _, tool := range slices.Sorted(maps.Keys(s.appLinks)) {
		uri := s.appLinks[tool]
		if !s.registered[componentKey{"resource", uri}] {
			errs = append(errs, fmt.Errorf("fastmcp: tool %q links to %q, which no resource serves", tool, uri))
		}
	}
	return errors.Join(errs...)
}

// withApp merges the ui entries of app, and the page uri from UI, into
// meta, over any entries of a Meta option under the same keys.
func withApp(meta mcp.Meta, app *AppConfig, uri string) mcp.Meta {
	if app != nil {
		// An empty config still declares the component an app.
		if _, set := meta["ui"].(map[string]any); !set {
			if meta == nil {
				meta = mcp.Meta{}
			}
			meta["ui"] = map[string]any{}
		}
		for key, value := range app.toMeta() {
			meta = withNested(meta, "ui", key, value)
		}
	}
	if uri != "" {
		meta = withNested(meta, "ui", "resourceUri", uri)
	}
	return meta
}

// linkApp records the page that the tool name links to, for
// [Server.CheckAppLinks], and forgets the page of an earlier tool by that
// name that this one replaces.
func (s *Server) linkApp(name string, cfg toolConfig) {
	uri := cfg.ui
	if uri == "" && cfg.app != nil {
		uri = cfg.app.ResourceURI
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if uri == "" {
		delete(s.appLinks, name)
		return
	}
	s.appLinks[name] = uri
}

// unlinkApp forgets the page that the removed tool name linked to.
func (s *Server) unlinkApp(name string) {
	s.mu.Lock()
	delete(s.appLinks, name)
	s.mu.Unlock()
}
