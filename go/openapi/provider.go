package openapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A provider serves an OpenAPI document's operations. Its components are
// built once, when it is made, as Python FastMCP builds them.
type provider struct {
	fastmcp.BaseProvider
	caller
	tools     []*tool
	resources []*resource
	templates []*template
}

type tool struct {
	route  *route
	wire   *mcp.Tool
	output *object
}

type resource struct {
	route *route
	wire  *mcp.Resource
}

type template struct {
	route  *route
	wire   *mcp.ResourceTemplate
	prefix string
	// params are the path parameters, in the template's order.
	params []string
}

func newProvider(cfg config, base string, routes []*route) *provider {
	p := &provider{caller: newCaller(cfg, base)}
	names := map[ComponentType]map[string]int{Tool: {}, Resource: {}, ResourceTemplate: {}}
	maps := append(slices.Clone(cfg.routeMaps), RouteMap{Type: Tool})
	for _, r := range routes {
		m := maps[slices.IndexFunc(maps, func(m RouteMap) bool { return m.matches(r.Route) })]
		kind := m.Type
		if cfg.routeMapFunc != nil {
			kind = cfg.routeMapFunc(r.Route, kind)
		}
		tags := slices.Concat(r.Tags, m.ComponentTags, cfg.tags)
		name := defaultName(r, cfg.names)
		switch kind {
		case Tool:
			p.addTool(cfg, r, uniqueName(names[Tool], name), tags)
		case Resource:
			p.addResource(cfg, r, uniqueName(names[Resource], name), tags)
		case ResourceTemplate:
			p.addTemplate(cfg, r, uniqueName(names[ResourceTemplate], name), tags)
		case Exclude:
		}
	}
	return p
}

// defaultName names an operation's component: by WithNames, else its
// operationId up to any "__", else its summary, else its method and path;
// slugified and cut to 56 characters.
func defaultName(r *route, names map[string]string) string {
	var name string
	switch {
	case r.OperationID != "" && names[r.OperationID] != "":
		name = names[r.OperationID]
	case r.OperationID != "":
		name, _, _ = strings.Cut(r.OperationID, "__")
	case r.Summary != "":
		name = r.Summary
	default:
		name = r.Method + "_" + r.Path
	}
	slug := slugify(name)
	if slug == "" {
		slug = slugify(r.Method + "_" + r.Path)
	}
	if len(slug) > 56 {
		slug = slug[:56]
	}
	return slug
}

var (
	separators   = regexp.MustCompile(`[\s\-.]+`)
	unslugged    = regexp.MustCompile(`[^a-zA-Z0-9_]`)
	underscoreRe = regexp.MustCompile(`_+`)
)

// slugify keeps letters, digits, and underscores, as Python FastMCP's
// _slugify does.
func slugify(text string) string {
	slug := separators.ReplaceAllString(text, "_")
	slug = unslugged.ReplaceAllString(slug, "")
	slug = underscoreRe.ReplaceAllString(slug, "_")
	return strings.Trim(slug, "_")
}

// uniqueName returns name, or name with a number suffix when another
// component of the same kind has it, skipping suffixed names already
// taken, such as an operation of its own called name_2.
func uniqueName(used map[string]int, name string) string {
	used[name]++
	if used[name] == 1 {
		return name
	}
	candidate := fmt.Sprintf("%s_%d", name, used[name])
	for used[candidate] > 0 {
		used[name]++
		candidate = fmt.Sprintf("%s_%d", name, used[name])
	}
	used[candidate]++
	return candidate
}

// customize applies the component function to c, when there is one.
func customize(cfg config, r *route, c *Component) {
	if cfg.componentFunc != nil {
		cfg.componentFunc(r.Route, c)
	}
}

// wireMeta lists the same sorted tags as native components, including [].
func wireMeta(meta map[string]any, tags []string) mcp.Meta {
	out := mcp.Meta{}
	maps.Copy(out, meta)
	ns := map[string]any{}
	switch existing := meta["fastmcp"].(type) {
	case mcp.Meta:
		maps.Copy(ns, existing)
	case map[string]any:
		maps.Copy(ns, existing)
	}
	// Visibility and auth checks can depend on tags set through Meta.
	if len(tags) == 0 {
		tags = fastmcp.ComponentTags(meta)
	}
	sorted := append([]string{}, tags...)
	slices.Sort(sorted)
	ns["tags"] = slices.Compact(sorted)
	out["fastmcp"] = ns
	return out
}

func (p *provider) addTool(cfg config, r *route, name string, tags []string) {
	output := r.outputSchema()
	if cfg.permissive && output != nil {
		output = permissiveOutputSchema(output)
	}
	description := cmp.Or(r.Description, r.Summary, "Executes "+r.Method+" "+r.Path)
	c := Component{Type: Tool, Name: name, Description: description, Tags: tags}
	customize(cfg, r, &c)
	wire := &mcp.Tool{
		Name:        c.Name,
		Title:       c.Title,
		Description: c.Description,
		InputSchema: r.inputSchema,
		Annotations: c.Annotations,
		Meta:        wireMeta(c.Meta, c.Tags),
	}
	if output != nil {
		wire.OutputSchema = output
	}
	p.tools = append(p.tools, &tool{route: r, wire: wire, output: output})
}

func (p *provider) addResource(cfg config, r *route, name string, tags []string) {
	c := Component{
		Type: Resource, Name: name, Tags: tags, MIMEType: mimeTypeOf(r),
		Description: cmp.Or(r.Description, r.Summary, "Represents "+r.Path),
	}
	customize(cfg, r, &c)
	p.resources = append(p.resources, &resource{route: r, wire: &mcp.Resource{
		URI:         "resource://" + name,
		Name:        c.Name,
		Title:       c.Title,
		Description: c.Description,
		MIMEType:    c.MIMEType,
		Meta:        wireMeta(c.Meta, c.Tags),
	}})
}

func (p *provider) addTemplate(cfg config, r *route, name string, tags []string) {
	var params []string
	for _, param := range r.params {
		if param.in == "path" {
			params = append(params, param.name)
		}
	}
	slices.Sort(params)
	prefix := "resource://" + name
	var uri strings.Builder
	uri.WriteString(prefix)
	for _, param := range params {
		uri.WriteString("/{")
		uri.WriteString(param)
		uri.WriteByte('}')
	}
	c := Component{
		Type: ResourceTemplate, Name: name, Tags: tags, MIMEType: mimeTypeOf(r),
		Description: cmp.Or(r.Description, r.Summary, "Template for "+r.Path),
	}
	customize(cfg, r, &c)
	p.templates = append(p.templates, &template{route: r, prefix: prefix, params: params, wire: &mcp.ResourceTemplate{
		URITemplate: uri.String(),
		Name:        c.Name,
		Title:       c.Title,
		Description: c.Description,
		MIMEType:    c.MIMEType,
		Meta:        wireMeta(c.Meta, c.Tags),
	}})
}

// mimeTypeOf returns the media type of a route's success response, as a
// resource reports it: the only one, else the first JSON type of the
// preferred list, else the first; application/json when there is none.
func mimeTypeOf(r *route) string {
	const fallback = "application/json"
	var resp *response
	for _, code := range successCodes {
		if i := slices.IndexFunc(r.responses, func(x response) bool { return x.code == code }); i >= 0 {
			resp = &r.responses[i]
			break
		}
	}
	if resp == nil {
		if i := slices.IndexFunc(r.responses, func(x response) bool { return strings.HasPrefix(x.code, "2") }); i >= 0 {
			resp = &r.responses[i]
		}
	}
	if resp == nil || resp.content.len() == 0 {
		return fallback
	}
	if resp.content.len() > 1 {
		for _, ct := range jsonMediaTypes {
			if resp.content.has(ct) {
				return ct
			}
		}
	}
	return resp.content.keys[0]
}

// ListTools returns the provider's tools.
func (p *provider) ListTools(context.Context) ([]*mcp.Tool, error) {
	out := make([]*mcp.Tool, len(p.tools))
	for i, t := range p.tools {
		c := *t.wire
		out[i] = &c
	}
	return out, nil
}

// ListResources returns the provider's resources.
func (p *provider) ListResources(context.Context) ([]*mcp.Resource, error) {
	out := make([]*mcp.Resource, len(p.resources))
	for i, r := range p.resources {
		c := *r.wire
		out[i] = &c
	}
	return out, nil
}

// ListResourceTemplates returns the provider's resource templates.
func (p *provider) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	out := make([]*mcp.ResourceTemplate, len(p.templates))
	for i, t := range p.templates {
		c := *t.wire
		out[i] = &c
	}
	return out, nil
}

// ForbidsTasks reports that no OpenAPI tool runs as a background task, as
// Python FastMCP forbids tasks on its OpenAPI components.
func (p *provider) ForbidsTasks(context.Context, string) bool { return true }

// CallTool calls the API for the tool req names.
func (p *provider) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	i := slices.IndexFunc(p.tools, func(t *tool) bool { return t.wire.Name == req.Params.Name })
	if i < 0 {
		return nil, false, nil
	}
	t := p.tools[i]
	args, err := decodeArguments(req.Params.Arguments)
	if err != nil {
		return nil, true, fastmcp.Errorf("invalid arguments: %v", err)
	}
	if missing := missingPathArguments(t.route, args); len(missing) > 0 {
		return nil, true, fastmcp.Errorf("Missing required arguments: %s", strings.Join(missing, ", "))
	}
	resp, err := p.send(ctx, t.route, args)
	if err != nil {
		return p.toolError(ctx, t.wire.Name, err)
	}
	return toolResult(resp, t.output), true, nil
}

// decodeArguments reads a call's arguments as an object; none is empty.
func decodeArguments(raw json.RawMessage) (*object, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return newObject(), nil
	}
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*object)
	if !ok {
		return nil, errors.New("arguments must be an object")
	}
	return o, nil
}

// toolResult turns a successful response into a tool result: JSON as
// structured content, wrapped under "result" when it is not an object or
// the output schema says so, and anything else as text.
func toolResult(resp *apiResponse, output *object) *mcp.CallToolResult {
	value, err := decode(resp.body)
	if err != nil {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: responseText(resp.body, resp.header.Get("Content-Type"))}}}
	}
	var meta mcp.Meta
	structured := value
	_, isObject := value.(*object)
	switch {
	case output != nil && truthy(output.get(wrapKey)):
		structured = objectOf("result", value)
	case output == nil && !isObject:
		structured = objectOf("result", value)
		meta = mcp.Meta{"fastmcp": map[string]any{"wrap_result": true}}
	case !isObject:
		structured = objectOf("result", value)
	}
	text, _ := marshal(structured)
	return &mcp.CallToolResult{
		Meta:              meta,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
		StructuredContent: json.RawMessage(text),
	}
}

// ReadResource calls the API for the resource or template at req's URI.
func (p *provider) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	uri := req.Params.URI
	var r *route
	var mimeType string
	args := newObject()
	if i := slices.IndexFunc(p.resources, func(x *resource) bool { return x.wire.URI == uri }); i >= 0 {
		r, mimeType = p.resources[i].route, p.resources[i].wire.MIMEType
	} else {
		for _, t := range p.templates {
			if values, ok := t.match(uri); ok {
				r, mimeType = t.route, t.wire.MIMEType
				for _, a := range t.route.arguments {
					if v, ok := values[a.openAPIName]; ok && a.location == "path" {
						args.set(a.name, v)
					}
				}
				break
			}
		}
	}
	if r == nil {
		return nil, false, nil
	}
	resp, err := p.send(ctx, r, args)
	if err != nil {
		return nil, true, p.readError(ctx, uri, err)
	}
	contents, err := resourceContents(uri, mimeType, resp)
	if err != nil {
		return nil, true, p.readError(ctx, uri, err)
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{contents}}, true, nil
}

// match returns the values of the template's variables in uri. A value
// is one path segment, percent-decoded. A fragment and a query are not
// part of the match.
func (t *template) match(uri string) (map[string]string, bool) {
	uri, _, _ = strings.Cut(uri, "#")
	uri, _, _ = strings.Cut(uri, "?")
	rest, ok := strings.CutPrefix(uri, t.prefix)
	if !ok {
		return nil, false
	}
	if len(t.params) == 0 {
		return nil, rest == ""
	}
	segments := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	if !strings.HasPrefix(rest, "/") || len(segments) != len(t.params) {
		return nil, false
	}
	values := map[string]string{}
	for i, s := range segments {
		if s == "" {
			return nil, false
		}
		values[t.params[i]] = pyUnquote(s)
	}
	return values, true
}

// resourceContents turns a successful response into a resource's
// contents: JSON as Python's json.dumps writes it, with the response's
// media type; text and XML as text; anything else as a blob.
func resourceContents(uri, mimeType string, resp *apiResponse) (*mcp.ResourceContents, error) {
	contentType := strings.ToLower(resp.header.Get("Content-Type"))
	mediaType := strings.TrimSpace(strings.Split(contentType, ";")[0])
	switch {
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		value, err := decode(resp.body)
		if err != nil {
			return nil, fmt.Errorf("the API's response is not valid JSON: %w", err)
		}
		return &mcp.ResourceContents{URI: uri, MIMEType: mediaType, Text: pyDumps(value, true)}, nil
	case strings.Contains(contentType, "text/") || strings.Contains(contentType, "application/xml"):
		return &mcp.ResourceContents{URI: uri, MIMEType: mimeType, Text: responseText(resp.body, resp.header.Get("Content-Type"))}, nil
	}
	return &mcp.ResourceContents{URI: uri, MIMEType: mimeType, Blob: resp.body}, nil
}
