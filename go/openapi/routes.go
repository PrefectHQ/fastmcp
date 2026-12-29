package openapi

import (
	"slices"
	"strconv"
	"strings"
)

// A Route is one operation of the document: an HTTP method on a path.
// [WithRouteMapFunc] and [WithComponentFunc] receive the route they decide
// about.
type Route struct {
	// Method is the HTTP method, in upper case, such as "GET".
	Method string
	// Path is the path template, such as "/users/{id}".
	Path string
	// OperationID is the operation's operationId, or "".
	OperationID string
	// Summary and Description are the operation's.
	Summary, Description string
	// Tags are the operation's tags.
	Tags []string
	// Extensions are the operation's x- fields, as encoding/json decodes
	// them.
	Extensions map[string]any
}

// A parameter is one of an operation's parameters.
type parameter struct {
	name, in, description, style string
	required                     bool
	explode                      *bool
	schema                       *object
}

// A requestBody is an operation's request body: each media type with its
// schema, in the order the document lists them, and its encodings.
type requestBody struct {
	required    bool
	description string
	content     *object
	encoding    map[string]*object
}

// contentType returns the body's first media type, which is the one
// Python FastMCP sends, and its schema.
func (b *requestBody) contentType() (string, *object) {
	if b == nil || b.content.len() == 0 {
		return "", nil
	}
	ct := b.content.keys[0]
	schema, _ := b.content.get(ct).(*object)
	return ct, schema
}

// A response is a success response, with each media type's schema; a
// media type without one has an empty schema.
type response struct {
	code    string
	content *object
}

// An argument says where a tool argument goes in the request: its
// location (path, query, header, cookie, or body) and its name there.
type argument struct {
	name, location, openAPIName string
}

// A route is a parsed operation, with the input schema and argument map
// computed once, as Python FastMCP's parser computes them.
type route struct {
	Route
	params          []parameter
	body            *requestBody
	responses       []response
	requestSchemas  *object
	responseSchemas *object
	version         string
	inputSchema     *object
	arguments       []argument
}

// httpMethods are the operations of a path item, in the order Python
// FastMCP reads them.
var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// routes parses every operation of the document.
func (d *document) routes() ([]*route, error) {
	defs, err := d.componentSchemas()
	if err != nil {
		return nil, err
	}
	var out []*route
	paths, _ := d.root.obj("paths")
	for _, path := range paths.keyList() {
		item, ok := paths.get(path).(*object)
		if !ok {
			continue
		}
		pathParams, _ := item.list("parameters")
		for _, method := range httpMethods {
			op, ok := item.obj(method)
			if !ok {
				continue
			}
			r, err := d.route(path, method, op, pathParams, defs)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (d *document) route(path, method string, op *object, pathParams []any, defs *object) (*route, error) {
	opParams, _ := op.list("parameters")
	params, err := d.parameters(append(slices.Clone(opParams), pathParams...))
	if err != nil {
		return nil, err
	}
	body, err := d.requestBody(op.get("requestBody"))
	if err != nil {
		return nil, err
	}
	responses, err := d.responses(op.get("responses"))
	if err != nil {
		return nil, err
	}
	r := &route{
		Route: Route{
			Method:     strings.ToUpper(method),
			Path:       path,
			Extensions: map[string]any{},
		},
		params:    params,
		body:      body,
		responses: responses,
		version:   d.version,
	}
	r.OperationID, _ = op.str("operationId")
	r.Summary, _ = op.str("summary")
	r.Description, _ = op.str("description")
	if tags, ok := op.list("tags"); ok {
		for _, t := range tags {
			if s, ok := t.(string); ok {
				r.Tags = append(r.Tags, s)
			}
		}
	}
	for _, k := range op.keyList() {
		if strings.HasPrefix(k, "x-") {
			r.Extensions[k] = toNative(op.get(k))
		}
	}
	r.requestSchemas = inputDependencies(params, body, defs)
	r.responseSchemas = outputDependencies(responses, defs)
	r.inputSchema, r.arguments = combineSchemas(r)
	return r, nil
}

// parameters extracts an operation's parameters, the operation's own
// before its path item's, keeping the first of each name and location.
func (d *document) parameters(list []any) ([]parameter, error) {
	var out []parameter
	seen := map[[2]string]bool{}
	for _, item := range list {
		resolved, err := d.resolve(item, false)
		if err != nil {
			return nil, err
		}
		p, ok := resolved.(*object)
		if !ok {
			continue
		}
		name, _ := p.str("name")
		in, _ := p.str("in")
		key := [2]string{name, in}
		if seen[key] {
			continue
		}
		seen[key] = true
		param := parameter{name: name, in: in}
		param.required, _ = p.get("required").(bool)
		param.description, _ = p.str("description")
		param.style, _ = p.str("style")
		if explode, ok := p.get("explode").(bool); ok {
			param.explode = &explode
		}
		var schema any
		if s := p.get("schema"); s != nil {
			schema = s
		} else if content, ok := p.obj("content"); ok && content.len() > 0 {
			if media, ok := content.get(content.keys[0]).(*object); ok {
				schema = media.get("schema")
			}
		}
		param.schema = newObject()
		if schema != nil {
			if param.schema, err = d.schemaValue(schema); err != nil {
				return nil, err
			}
		}
		if example := p.get("example"); example != nil {
			param.schema.del("example")
			param.schema.del("examples")
			param.schema.set("example", example)
		}
		out = append(out, param)
	}
	return out, nil
}

// requestBody extracts an operation's request body, or nil when it has
// none.
func (d *document) requestBody(v any) (*requestBody, error) {
	if v == nil {
		return nil, nil
	}
	resolved, err := d.resolve(v, false)
	if err != nil {
		return nil, err
	}
	o, ok := resolved.(*object)
	if !ok {
		return nil, nil
	}
	body := &requestBody{content: newObject(), encoding: map[string]*object{}}
	body.required, _ = o.get("required").(bool)
	body.description, _ = o.str("description")
	content, _ := o.obj("content")
	for _, mediaType := range content.keyList() {
		media, ok := content.get(mediaType).(*object)
		if !ok {
			continue
		}
		if enc, ok := media.obj("encoding"); ok && enc.len() > 0 {
			body.encoding[mediaType] = enc
		}
		if schema := media.get("schema"); schema != nil {
			value, err := d.schemaValue(schema)
			if err != nil {
				return nil, err
			}
			body.content.set(mediaType, value)
		}
	}
	return body, nil
}

// isSuccessCode reports whether a response key is a success: a 2xx code,
// "2XX", or "default".
func isSuccessCode(code string) bool {
	if n, err := strconv.Atoi(code); err == nil {
		return n >= 200 && n < 300
	}
	lower := strings.ToLower(code)
	return lower == "default" || lower == "2xx"
}

// responses extracts the primary success response, the one a tool's
// output schema comes from, and the other success responses that have no
// body, which mean the operation may answer without one.
func (d *document) responses(v any) ([]response, error) {
	all, _ := v.(*object)
	if all.len() == 0 {
		return nil, nil
	}
	primary := ""
	for _, code := range []string{"200", "201", "202", "204", "207"} {
		if all.has(code) {
			primary = code
			break
		}
	}
	if primary == "" {
		for _, code := range all.keyList() {
			if isSuccessCode(code) {
				primary = code
				break
			}
		}
	}
	if primary == "" {
		return nil, nil
	}
	resolved, err := d.resolve(all.get(primary), false)
	if err != nil {
		return nil, err
	}
	first := response{code: primary, content: newObject()}
	if o, ok := resolved.(*object); ok {
		content, _ := o.obj("content")
		for _, mediaType := range content.keyList() {
			media, _ := content.get(mediaType).(*object)
			schema := media.get("schema")
			if schema == nil {
				if !first.content.has(mediaType) {
					first.content.set(mediaType, newObject())
				}
				continue
			}
			value, err := d.schemaValue(schema)
			if err != nil {
				return nil, err
			}
			if name := topLevelSchemaName(schema); name != "" {
				value.set("x-fastmcp-top-level-schema", name)
			}
			first.content.set(mediaType, value)
		}
	}
	out := []response{first}
	for _, code := range all.keyList() {
		if code == primary || !strings.HasPrefix(code, "2") {
			continue
		}
		resolved, err := d.resolve(all.get(code), false)
		if err != nil {
			continue
		}
		if o, ok := resolved.(*object); ok && !o.truthy("content") {
			out = append(out, response{code: code, content: newObject()})
		}
	}
	return out, nil
}

// topLevelSchemaName returns the component a response schema refers to
// as a whole, as in {"$ref": "#/components/schemas/Pet"}, and "" for a
// pointer into a component or anything else.
func topLevelSchemaName(schema any) string {
	o, ok := schema.(*object)
	if !ok {
		return ""
	}
	ref, _ := o.str("$ref")
	name, ok := strings.CutPrefix(ref, componentsPrefix)
	if !ok || strings.Contains(name, "/") {
		return ""
	}
	return name
}

// dependencies returns the names of the definitions schema refers to,
// directly or through other definitions, added to collected. With
// followDiscriminator, the subtypes a discriminator mapping names count
// too, since their names are plain strings, not references.
func dependencies(schema any, defs *object, collected map[string]bool, followDiscriminator bool) {
	var collect func(name string)
	var find func(v any)
	collect = func(name string) {
		if !collected[name] && defs.has(name) {
			collected[name] = true
			find(defs.get(name))
		}
	}
	find = func(v any) {
		switch v := v.(type) {
		case *object:
			if ref, ok := v.str("$ref"); ok {
				if name := refComponentName(ref); name != "" {
					collect(name)
				}
			}
			if followDiscriminator {
				if d, ok := v.obj("discriminator"); ok {
					mapping, _ := d.obj("mapping")
					for _, k := range mapping.keyList() {
						if target, ok := mapping.get(k).(string); ok {
							if name := discriminatorTargetName(target); name != "" {
								collect(name)
							}
						}
					}
				}
			}
			for _, k := range v.keyList() {
				find(v.get(k))
			}
		case []any:
			for _, item := range v {
				find(item)
			}
		}
	}
	find(schema)
}

// pick returns the definitions of defs that names holds, in defs' order.
func pick(defs *object, names map[string]bool) *object {
	out := newObject()
	for _, k := range defs.keyList() {
		if names[k] {
			out.set(k, defs.get(k))
		}
	}
	return out
}

// inputDependencies returns the definitions the parameters and request
// body need.
func inputDependencies(params []parameter, body *requestBody, defs *object) *object {
	needed := map[string]bool{}
	for _, p := range params {
		dependencies(p.schema, defs, needed, false)
	}
	if body != nil {
		for _, ct := range body.content.keyList() {
			dependencies(body.content.get(ct), defs, needed, true)
		}
	}
	return pick(defs, needed)
}

// outputDependencies returns the definitions the responses need.
func outputDependencies(responses []response, defs *object) *object {
	needed := map[string]bool{}
	for _, r := range responses {
		for _, ct := range r.content.keyList() {
			schema, _ := r.content.get(ct).(*object)
			dependencies(schema, defs, needed, false)
			if name, ok := schema.str("x-fastmcp-top-level-schema"); ok && defs.has(name) {
				needed[name] = true
				dependencies(defs.get(name), defs, needed, false)
			}
		}
	}
	return pick(defs, needed)
}
