package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"runtime/debug"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sdkModule is the path of the SDK module whose version the manifest
// reports as its protocol library.
const sdkModule = "github.com/modelcontextprotocol/go-sdk"

// Manifest returns a description of the server as JSON, in the shape of
// the output of Python FastMCP's `fastmcp inspect --format fastmcp`: the
// server's identity, the versions that produced the manifest, and every
// tool, prompt, resource, and resource template with its tags, icons,
// annotations, and _meta. The JSON is indented with two spaces.
//
// Manifest lists the components the way a client that has not signed in
// does, as Python's inspect does. The server's middleware runs, so it can
// add or remove components, and components that mounted servers and
// providers serve are included. A component whose auth checks refuse a
// caller with no token is left out. Skills appear as the resources and
// templates that serve them. The lists are in the order a client sees
// them, sorted by name or URI.
//
// Manifest does not start the server's lifespan and does not count as
// serving, so it is safe to call before [Server.AddSkill], and a tool
// served by a provider whose list needs its lifespan may be missing.
//
// Python and this package differ in these ways:
//
//   - environment.fastmcp is this module's version and environment.mcp is
//     the Go SDK's version.
//   - A resource template's parameters schema has one required string
//     property per variable, because the template does not keep the
//     schema of its parameters type. Python's has the parameters' types.
//   - The read-only and idempotent hints of a tool print false only when
//     set with [ReadOnlyHint] or [IdempotentHint], and only for the
//     server's own tools; the SDK cannot tell false from unset, so a
//     mounted server's tool shows null.
//   - A component's tags are sorted, where Python lists them in set order.
//   - Components are listed sorted by name or URI, where Python lists them
//     in registration order.
//   - server.capabilities is the constant that Python reports, not what
//     this server advertises.
func (s *Server) Manifest(ctx context.Context) ([]byte, error) {
	// The listing is the server's own work, not a request, so a
	// Telemetry records none of it.
	ctx = untraced(context.WithValue(ctx, manifestListingKey{}, true))
	m := &mountedServer{child: s, listsOwn: true}
	tools, err := m.ListTools(ctx)
	if err != nil {
		return nil, fmt.Errorf("fastmcp: manifest: tools: %w", err)
	}
	prompts, err := m.ListPrompts(ctx)
	if err != nil {
		return nil, fmt.Errorf("fastmcp: manifest: prompts: %w", err)
	}
	resources, err := m.ListResources(ctx)
	if err != nil {
		return nil, fmt.Errorf("fastmcp: manifest: resources: %w", err)
	}
	templates, err := m.ListResourceTemplates(ctx)
	if err != nil {
		return nil, fmt.Errorf("fastmcp: manifest: resource templates: %w", err)
	}

	doc := manifestDocument{
		Server: manifestServer{
			Name:         s.name,
			Instructions: orNull(s.cfg.instructions),
			Version:      orNull(s.cfg.version),
			WebsiteURL:   orNull(s.cfg.display.websiteURL),
			Icons:        orNullList(s.cfg.display.icons),
			Generation:   manifestGeneration,
			Capabilities: manifestCapabilities,
		},
		Environment: manifestEnvironment{FastMCP: Version(), MCP: sdkVersion(debug.ReadBuildInfo())},
		Prompts:     mapList(prompts, manifestPromptOf),
		Resources:   mapList(resources, manifestResourceOf),
		Templates:   mapList(templates, manifestTemplateOf),
	}
	hints := s.manifestHints()
	for _, t := range tools {
		info, err := manifestToolOf(t, hints[t.Annotations])
		if err != nil {
			return nil, fmt.Errorf("fastmcp: manifest: tool %q: %w", t.Name, err)
		}
		doc.Tools = append(doc.Tools, info)
	}
	if doc.Tools == nil {
		doc.Tools = []manifestTool{}
	}
	// Encoding to a buffer with HTML escaping off keeps "<" and "&" in
	// schemas and URIs as written, as Python's output has them.
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("fastmcp: manifest: %w", err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// mountedMarker is the _meta key that a mounted server's components carry
// while Manifest lists them, so that the manifest can show them as Python
// does. It never reaches a client.
const mountedMarker = "fastmcp.manifest.mounted"

type manifestListingKey struct{}

// markMounted returns copies of the components a mounted server lists,
// marked as mounted, when ctx belongs to a Manifest call. Python copies a
// mounted component's fastmcp.tags into the meta that inspect shows, and
// the manifest needs to know which components came through a mount to do
// the same without listing them twice.
func markMounted[T any](ctx context.Context, m *mountedServer, items []*T, meta func(*T) *mcp.Meta) []*T {
	if m.listsOwn || ctx.Value(manifestListingKey{}) == nil {
		return items
	}
	out := make([]*T, len(items))
	for i, item := range items {
		copied := *item
		out[i] = &copied
		m := meta(out[i])
		marked := mcp.Meta(maps.Clone(map[string]any(*m)))
		if marked == nil {
			marked = mcp.Meta{}
		}
		marked[mountedMarker] = true
		*m = marked
	}
	return out
}

// manifestGeneration is Python FastMCP's server generation for a FastMCP
// server, which the manifest reports for every server.
const manifestGeneration = 2

// manifestCapabilities is the capabilities value that Python's inspect
// reports for every server.
var manifestCapabilities = json.RawMessage(`{
  "tools": {"listChanged": true},
  "resources": {"subscribe": false, "listChanged": false},
  "prompts": {"listChanged": false},
  "logging": {}
}`)

// sdkVersion returns the version of the Go SDK module in info, without a
// leading "v", or "unknown" when info does not list it.
func sdkVersion(info *debug.BuildInfo, ok bool) string {
	if ok {
		for _, dep := range info.Deps {
			if dep.Path == sdkModule {
				return strings.TrimPrefix(dep.Version, "v")
			}
		}
	}
	return "unknown"
}

type manifestDocument struct {
	Server      manifestServer      `json:"server"`
	Environment manifestEnvironment `json:"environment"`
	Tools       []manifestTool      `json:"tools"`
	Prompts     []manifestPrompt    `json:"prompts"`
	Resources   []manifestResource  `json:"resources"`
	Templates   []manifestTemplate  `json:"templates"`
}

type manifestServer struct {
	Name         string          `json:"name"`
	Instructions *string         `json:"instructions"`
	Version      *string         `json:"version"`
	WebsiteURL   *string         `json:"website_url"`
	Icons        []mcp.Icon      `json:"icons"`
	Generation   int             `json:"generation"`
	Capabilities json.RawMessage `json:"capabilities"`
}

type manifestEnvironment struct {
	FastMCP string `json:"fastmcp"`
	MCP     string `json:"mcp"`
}

type manifestTool struct {
	Key          string             `json:"key"`
	Name         string             `json:"name"`
	Description  *string            `json:"description"`
	InputSchema  any                `json:"input_schema"`
	OutputSchema any                `json:"output_schema"`
	Annotations  *manifestToolHints `json:"annotations"`
	Tags         []string           `json:"tags"`
	Title        *string            `json:"title"`
	Icons        []mcp.Icon         `json:"icons"`
	Meta         map[string]any     `json:"meta"`
}

type manifestPrompt struct {
	Key         string                   `json:"key"`
	Name        string                   `json:"name"`
	Description *string                  `json:"description"`
	Arguments   []manifestPromptArgument `json:"arguments"`
	Tags        []string                 `json:"tags"`
	Title       *string                  `json:"title"`
	Icons       []mcp.Icon               `json:"icons"`
	Meta        map[string]any           `json:"meta"`
}

type manifestResource struct {
	Key         string               `json:"key"`
	URI         string               `json:"uri"`
	Name        *string              `json:"name"`
	Description *string              `json:"description"`
	MIMEType    *string              `json:"mime_type"`
	Annotations *manifestAnnotations `json:"annotations"`
	Tags        []string             `json:"tags"`
	Title       *string              `json:"title"`
	Icons       []mcp.Icon           `json:"icons"`
	Meta        map[string]any       `json:"meta"`
}

type manifestTemplate struct {
	Key         string               `json:"key"`
	URITemplate string               `json:"uri_template"`
	Name        *string              `json:"name"`
	Description *string              `json:"description"`
	MIMEType    *string              `json:"mime_type"`
	Parameters  any                  `json:"parameters"`
	Annotations *manifestAnnotations `json:"annotations"`
	Tags        []string             `json:"tags"`
	Title       *string              `json:"title"`
	Icons       []mcp.Icon           `json:"icons"`
	Meta        map[string]any       `json:"meta"`
}

// manifestToolHints is a tool's annotations under the names Python's
// model_dump gives them.
type manifestToolHints struct {
	Title           *string `json:"title"`
	ReadOnlyHint    *bool   `json:"read_only_hint"`
	DestructiveHint *bool   `json:"destructive_hint"`
	IdempotentHint  *bool   `json:"idempotent_hint"`
	OpenWorldHint   *bool   `json:"open_world_hint"`
}

// manifestAnnotations is a resource's annotations under the names Python's
// model_dump gives them.
type manifestAnnotations struct {
	Audience     []mcp.Role `json:"audience"`
	Priority     *float64   `json:"priority"`
	LastModified *string    `json:"last_modified"`
}

type manifestPromptArgument struct {
	Name        string  `json:"name"`
	Title       *string `json:"title"`
	Description *string `json:"description"`
	Required    bool    `json:"required"`
}

// falseHints names the tool hints that the author set to false on purpose.
// The SDK's bool fields cannot tell false from unset, so the server keeps
// this beside the tool for the manifest.
type falseHints struct{ readOnly, idempotent bool }

type toolHints struct {
	annotations *mcp.ToolAnnotations
	explicit    falseHints
}

// recordFalseHints remembers the hints of the tool name that were set to
// false, and forgets any recorded for a tool it replaces.
func (s *Server) recordFalseHints(tool *mcp.Tool, hints falseHints) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hints == (falseHints{}) {
		delete(s.falseHints, tool.Name)
		return
	}
	if s.falseHints == nil {
		s.falseHints = map[string]toolHints{}
	}
	s.falseHints[tool.Name] = toolHints{tool.Annotations, hints}
}

// Renames keep the annotations object. Replacing annotations or taking
// another tool's name must not inherit the previous hints.
func (s *Server) manifestHints() map[*mcp.ToolAnnotations]falseHints {
	hints := make(map[*mcp.ToolAnnotations]falseHints)
	s.mu.Lock()
	for _, h := range s.falseHints {
		hints[h.annotations] = h.explicit
	}
	s.mu.Unlock()
	v := s.versioned
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, entries := range v.byKey {
		for _, e := range entries {
			if e.hints.annotations != nil {
				hints[e.hints.annotations] = e.hints.explicit
			}
		}
	}
	return hints
}

// manifestToolOf describes a tool the server lists. Hints of a tool that
// the server did not register itself, such as a mounted server's, show
// false as null.
func manifestToolOf(t *mcp.Tool, explicit falseHints) (manifestTool, error) {
	input, err := objectSchema(t.InputSchema)
	if err != nil {
		return manifestTool{}, err
	}
	var hints *manifestToolHints
	if a := t.Annotations; a != nil {
		hints = &manifestToolHints{
			Title:           orNull(a.Title),
			ReadOnlyHint:    hintOrNull(a.ReadOnlyHint, explicit.readOnly),
			DestructiveHint: a.DestructiveHint,
			IdempotentHint:  hintOrNull(a.IdempotentHint, explicit.idempotent),
			OpenWorldHint:   a.OpenWorldHint,
		}
	}
	return manifestTool{
		Key:          "tool:" + t.Name + "@",
		Name:         t.Name,
		Description:  orNull(t.Description),
		InputSchema:  input,
		OutputSchema: t.OutputSchema,
		Annotations:  hints,
		Tags:         ComponentTags(t.Meta),
		Title:        orNull(t.Title),
		Icons:        orNullList(t.Icons),
		Meta:         publicMeta(t.Meta),
	}, nil
}

// objectSchema returns a tool's input schema as a JSON object that always
// has "properties", as Python's does for a tool with no arguments, though
// the SDK leaves an empty one out. A nil schema is an empty object schema.
func objectSchema(schema any) (map[string]any, error) {
	out := map[string]any{}
	if schema != nil {
		data, err := json.Marshal(schema)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, err
		}
	}
	if out["type"] == "object" && out["properties"] == nil {
		out["properties"] = map[string]any{}
	}
	return out, nil
}

func manifestPromptOf(p *mcp.Prompt) manifestPrompt {
	var args []manifestPromptArgument
	for _, a := range p.Arguments {
		args = append(args, manifestPromptArgument{
			Name:        a.Name,
			Title:       orNull(a.Title),
			Description: orNull(a.Description),
			Required:    a.Required,
		})
	}
	return manifestPrompt{
		Key:         "prompt:" + p.Name + "@",
		Name:        p.Name,
		Description: orNull(p.Description),
		Arguments:   args,
		Tags:        ComponentTags(p.Meta),
		Title:       orNull(p.Title),
		Icons:       orNullList(p.Icons),
		Meta:        publicMeta(p.Meta),
	}
}

func manifestResourceOf(r *mcp.Resource) manifestResource {
	return manifestResource{
		Key:         "resource:" + r.URI + "@",
		URI:         r.URI,
		Name:        orNull(r.Name),
		Description: orNull(r.Description),
		MIMEType:    orNull(r.MIMEType),
		Annotations: manifestAnnotationsOf(r.Annotations),
		Tags:        ComponentTags(r.Meta),
		Title:       orNull(r.Title),
		Icons:       orNullList(r.Icons),
		Meta:        publicMeta(r.Meta),
	}
}

func manifestTemplateOf(t *mcp.ResourceTemplate) manifestTemplate {
	return manifestTemplate{
		Key:         "template:" + t.URITemplate + "@",
		URITemplate: t.URITemplate,
		Name:        orNull(t.Name),
		Description: orNull(t.Description),
		MIMEType:    orNull(t.MIMEType),
		Parameters:  templateParameters(t.URITemplate),
		Annotations: manifestAnnotationsOf(t.Annotations),
		Tags:        ComponentTags(t.Meta),
		Title:       orNull(t.Title),
		Icons:       orNullList(t.Icons),
		Meta:        publicMeta(t.Meta),
	}
}

func manifestAnnotationsOf(a *mcp.Annotations) *manifestAnnotations {
	if a == nil {
		return nil
	}
	out := &manifestAnnotations{Audience: a.Audience, LastModified: orNull(a.LastModified)}
	if a.HasPriority() {
		out.Priority = &a.Priority
	}
	return out
}

// templateParameters returns the JSON schema of a template's parameters:
// an object with one required string property for each variable, or nil
// when the template cannot be parsed.
func templateParameters(uriTemplate string) any {
	parsed, err := parseTemplate(uriTemplate)
	if err != nil {
		return nil
	}
	properties := map[string]any{}
	required := []string{}
	for _, name := range parsed.vars {
		properties[name] = map[string]any{"type": "string"}
		required = append(required, name)
	}
	return map[string]any{
		"additionalProperties": false,
		"properties":           properties,
		"required":             required,
		"type":                 "object",
	}
}

// publicMeta returns a component's _meta as Python's inspect shows it: as
// the author wrote it, without the tags and the empty fastmcp entry that
// the server adds. A component that came through a mount shows the _meta
// it was listed with, whose fastmcp.tags is always there, as Python's
// does. It returns nil when nothing is left.
func publicMeta(meta mcp.Meta) map[string]any {
	out := maps.Clone(map[string]any(meta))
	_, mounted := out[mountedMarker]
	delete(out, mountedMarker)
	ns, isMap := out["fastmcp"].(map[string]any)
	if !isMap && !mounted {
		return nilIfEmpty(out)
	}
	ns = maps.Clone(ns)
	if mounted {
		if ns == nil {
			ns = map[string]any{}
		}
		if ns["tags"] == nil {
			ns["tags"] = []string{}
		}
	} else {
		delete(ns, "tags")
	}
	if len(ns) > 0 {
		out["fastmcp"] = ns
	} else {
		delete(out, "fastmcp")
	}
	return nilIfEmpty(out)
}

func nilIfEmpty(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// hintOrNull returns a hint as the manifest shows it: true, false when
// the author set it to false, and null otherwise.
func hintOrNull(value, setToFalse bool) *bool {
	if !value && !setToFalse {
		return nil
	}
	return &value
}

func orNullList[T any](items []T) []T {
	if len(items) == 0 {
		return nil
	}
	return items
}

// mapList returns f of each item, as a list that is never nil, so that
// JSON shows an empty list as [] where Python does.
func mapList[T, U any](items []T, f func(T) U) []U {
	out := make([]U, 0, len(items))
	for _, item := range items {
		out = append(out, f(item))
	}
	return out
}
