package openapi

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"mime/multipart"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// A builtRequest is an API request before it is sent: everything
// Python FastMCP's RequestDirector.build decides.
type builtRequest struct {
	method  string
	url     string
	query   []queryPair
	headers [][2]string
	cookies [][2]string
	body    []byte
	// contentType is the Content-Type of body, or "".
	contentType string
	hasBody     bool
}

type queryPair struct{ name, value string }

var pathTemplateParam = regexp.MustCompile(`\{([^{}]+)\}`)

// missingPathArguments names the arguments of path parameters in the
// path template that the call gives no value, or null, which leaves no
// URL to send.
func missingPathArguments(r *route, args *object) []string {
	inTemplate := map[string]bool{}
	for _, m := range pathTemplateParam.FindAllStringSubmatch(r.Path, -1) {
		inTemplate[m[1]] = true
	}
	aliases := map[string][]string{}
	for _, a := range r.arguments {
		if a.location == "path" {
			aliases[a.openAPIName] = append(aliases[a.openAPIName], a.name)
		}
	}
	var missing []string
	for _, p := range r.params {
		names := aliases[p.name]
		if p.in != "path" || !inTemplate[p.name] || len(names) == 0 {
			continue
		}
		given := slices.ContainsFunc(names, func(n string) bool { return args.get(n) != nil })
		if !given {
			missing = append(missing, names[0])
		}
	}
	return missing
}

// jsonNull stands for a body that is JSON null, which differs from no
// body.
type jsonNull struct{}

// unflatten sorts a call's arguments into the request's path, query,
// header, and cookie parameters and its body, by the route's argument
// map. An argument the map does not name is dropped, unless the JSON body
// accepts extra fields, where it goes. A null goes only into a JSON body
// whose schema accepts null; elsewhere it means the argument is absent.
func unflatten(r *route, args *object) (path, query, header, cookie *object, body any) {
	path, query, header, cookie = newObject(), newObject(), newObject(), newObject()
	bodyProps := newObject()
	extra := r.jsonBodyAcceptsExtraProperties()
	for _, name := range args.keyList() {
		value := args.get(name)
		i := slices.IndexFunc(r.arguments, func(a argument) bool { return a.name == name })
		var a argument
		switch {
		case i >= 0:
			a = r.arguments[i]
		case extra:
			a = argument{name: name, location: "body", openAPIName: name}
		default:
			continue
		}
		if value == nil && !r.bodyAcceptsNull(a) {
			continue
		}
		switch a.location {
		case "path":
			path.set(a.openAPIName, value)
		case "query":
			query.set(a.openAPIName, value)
		case "header":
			header.set(a.openAPIName, value)
		case "cookie":
			cookie.set(a.openAPIName, value)
		case "body":
			bodyProps.set(a.openAPIName, value)
		}
	}
	ct, schema := r.body.contentType()
	switch {
	case bodyProps.len() > 0 && bodyIsFlattened(schema, r.requestSchemas):
		body = bodyProps
	case bodyProps.len() == 1:
		body = bodyProps.get(bodyProps.keys[0])
		if body == nil {
			body = jsonNull{}
		}
	case bodyProps.len() > 0:
		body = bodyProps
	case r.body != nil && r.body.required && isJSONMediaType(ct) && bodyIsFlattened(schema, r.requestSchemas):
		// Flattened properties are optional arguments; leaving all of them
		// out of a required body still sends an empty object.
		body = newObject()
	}
	return path, query, header, cookie, body
}

// bodyAcceptsNull reports whether a null argument for a goes into the
// body: a is a body argument of a JSON body, and the input schema accepts
// null for it.
func (r *route) bodyAcceptsNull(a argument) bool {
	ct, _ := r.body.contentType()
	if a.location != "body" || !isJSONMediaType(ct) {
		return false
	}
	props, _ := r.inputSchema.obj("properties")
	defs, _ := r.inputSchema.obj("$defs")
	schema, ok := props.vals[a.name]
	if !ok {
		schema = r.inputSchema.get("additionalProperties")
		if schema == nil {
			schema = false
		}
	}
	return acceptsNull(schema, defs, 0)
}

// acceptsNull reports whether schema accepts the JSON value null. Only
// the keywords that can refuse null matter.
func acceptsNull(schema any, defs *object, depth int) bool {
	if depth > maxRefHops {
		return false
	}
	switch s := schema.(type) {
	case bool:
		return s
	case *object:
		return objectAcceptsNull(s, defs, depth)
	}
	return true
}

func objectAcceptsNull(s, defs *object, depth int) bool {
	switch t := s.get("type").(type) {
	case string:
		if t != "null" {
			return false
		}
	case []any:
		if !containsValue(t, "null") {
			return false
		}
	}
	if enum, ok := s.list("enum"); ok && !containsNull(enum) {
		return false
	}
	if s.has("const") && s.get("const") != nil {
		return false
	}
	if ref, ok := s.str("$ref"); ok && strings.HasPrefix(ref, defsPrefix) {
		if !acceptsNull(resolveDefinitionPointer(defs, strings.TrimPrefix(ref, defsPrefix)), defs, depth+1) {
			return false
		}
	}
	if allOf, ok := s.list("allOf"); ok {
		for _, m := range allOf {
			if !acceptsNull(m, defs, depth+1) {
				return false
			}
		}
	}
	if anyOf, ok := s.list("anyOf"); ok && !slices.ContainsFunc(anyOf, func(m any) bool { return acceptsNull(m, defs, depth+1) }) {
		return false
	}
	if oneOf, ok := s.list("oneOf"); ok {
		n := 0
		for _, m := range oneOf {
			if acceptsNull(m, defs, depth+1) {
				n++
			}
		}
		if n != 1 {
			return false
		}
	}
	if not, ok := s.vals["not"]; ok && acceptsNull(not, defs, depth+1) {
		return false
	}
	return true
}

// build turns a call's arguments into the request to send, serializing
// each parameter in its OpenAPI style.
func build(r *route, base string, args *object) (*builtRequest, error) {
	path, query, header, cookie, body := unflatten(r, args)
	req := &builtRequest{method: r.Method}
	req.query = serializeQuery(r, query)
	u, err := buildURL(r, base, path)
	if err != nil {
		return nil, err
	}
	req.url = u
	for _, name := range header.keyList() {
		explode := false
		if p := r.param("header", name); p != nil && p.explode != nil {
			explode = *p.explode
		}
		value := simpleString(header.get(name), explode)
		if strings.ContainsAny(value, "\r\n") {
			return nil, fmt.Errorf("Header parameter '%s' contains a line break", name) //nolint:staticcheck // Python FastMCP returns this wording to clients.
		}
		req.headers = append(req.headers, [2]string{name, value})
	}
	if body != nil {
		if err = req.setBody(r, body); err != nil {
			return nil, err
		}
	}
	req.cookies, err = serializeCookies(r, cookie)
	return req, err
}

// param returns the route's parameter by location and name, or nil.
func (r *route) param(in, name string) *parameter {
	for i := range r.params {
		if r.params[i].in == in && r.params[i].name == name {
			return &r.params[i]
		}
	}
	return nil
}

// setBody encodes body by the request body's first media type: multipart
// and URL-encoded forms for an object, JSON for an object, an array, or a
// JSON media type, and the value as text for anything else.
func (req *builtRequest) setBody(r *route, body any) error {
	raw, schema := r.body.contentType()
	declared := strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	req.hasBody = true
	fields, isObject := body.(*object)
	_, isList := body.([]any)
	switch {
	case body == jsonNull{}:
		req.body = []byte("null")
		req.contentType = cmp.Or(raw, "application/json")
	case declared == "multipart/form-data" && isObject:
		req.setMultipart(fields, r.body.encoding[raw])
	case declared == "application/x-www-form-urlencoded" && isObject:
		defs := r.requestSchemas.clone()
		if own, ok := schema.obj("$defs"); ok {
			for _, k := range own.keyList() {
				defs.set(k, own.get(k))
			}
		}
		req.body = []byte(formData(fields, schema, r.body.encoding[raw], defs))
		req.contentType = "application/x-www-form-urlencoded"
	case isObject || isList || declared == "application/json" || strings.HasSuffix(declared, "+json"):
		// A media type other than plain application/json is written as
		// Python's json.dumps writes it, as Python FastMCP sends it.
		if raw != "application/json" && strings.Contains(declared, "json") {
			req.body = []byte(pyDumps(body, true))
			req.contentType = raw
			break
		}
		encoded, err := marshal(body)
		if err != nil {
			return err
		}
		req.body = encoded
		req.contentType = "application/json"
	default:
		req.body = []byte(scalarString(body))
		req.contentType = raw
		if text, isString := body.(string); isString {
			encoded, err := encodeText(text, raw)
			if err != nil {
				return err
			}
			req.body = encoded
		}
	}
	return nil
}

// setMultipart writes fields as multipart/form-data: a list of strings
// with the default encoding repeats the field, and every other value is
// one field.
func (req *builtRequest) setMultipart(fields, encoding *object) {
	// The writer targets a bytes.Buffer, whose writes always succeed.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, name := range fields.keyList() {
		value := fields.get(name)
		enc, _ := encoding.obj(name)
		if list, ok := value.([]any); ok && len(list) > 0 && allStrings(list) && defaultMultipartEncoding(enc) {
			for _, item := range list {
				text, _ := item.(string)
				_ = w.WriteField(name, text)
			}
			continue
		}
		_ = w.WriteField(name, scalarString(value))
	}
	_ = w.Close()
	req.body = buf.Bytes()
	req.contentType = w.FormDataContentType()
}

func allStrings(list []any) bool {
	for _, v := range list {
		if _, ok := v.(string); !ok {
			return false
		}
	}
	return true
}

// defaultMultipartEncoding reports whether a part's encoding is the
// default, set explicitly or left out.
func defaultMultipartEncoding(enc *object) bool {
	defaults := objectOf("style", "form", "explode", true, "contentType", "text/plain", "allowReserved", false, "headers", newObject())
	for _, k := range enc.keyList() {
		if !defaults.has(k) || !equal(enc.get(k), defaults.get(k)) {
			return false
		}
	}
	return true
}

// formData encodes a URL-encoded form's fields, in the order of the
// call's arguments. A field whose schema is
// an object, or an array of objects, is JSON, as the OpenAPI encoding
// object's default content type for it says, unless its encoding names
// another; scalars and arrays of scalars use the form's own encoding.
func formData(fields, schema, encoding, defs *object) string {
	props, extra := formPropertySchemas(schema, defs)
	var form []string
	add := func(name, value string) { form = append(form, url.QueryEscape(name)+"="+url.QueryEscape(value)) }
	for _, name := range fields.keyList() {
		value := fields.get(name)
		var asJSON bool
		enc, _ := encoding.obj(name)
		if ct, ok := enc.str("contentType"); ok {
			asJSON = isJSONMediaType(ct)
		} else {
			prop := props.get(name)
			if prop == nil {
				prop = extra
			}
			list, isList := value.([]any)
			_, isObject := value.(*object)
			asJSON = (isObject || value == nil) && schemaIsObject(prop, defs, nil) ||
				isList && schemaIsArrayOfObjects(prop, defs, list, nil)
		}
		if list, ok := value.([]any); ok && !asJSON {
			for _, item := range list {
				add(name, scalarString(item))
			}
			continue
		}
		if asJSON {
			add(name, pyDumps(value, true))
			continue
		}
		add(name, formScalar(value))
	}
	return strings.Join(form, "&")
}

// formScalar writes a form value as httpx does, with null as empty.
func formScalar(v any) string {
	if v == nil {
		return ""
	}
	return scalarString(v)
}

// formPropertySchemas collects a form body's property schemas through
// references and allOf, and the additionalProperties schema that applies
// to other names.
func formPropertySchemas(schema, defs *object) (*object, any) {
	props := newObject()
	var extra any
	var collect func(s any, active []string)
	collect = func(s any, active []string) {
		resolved, active := resolveSchemaRef(s, defs, active)
		if resolved == nil {
			return
		}
		if p, ok := resolved.obj("properties"); ok {
			for _, k := range p.keyList() {
				props.set(k, p.get(k))
			}
		}
		if e, ok := resolved.obj("additionalProperties"); ok && extra == nil {
			extra = e
		}
		if allOf, ok := resolved.list("allOf"); ok {
			for _, m := range allOf {
				collect(m, active)
			}
		}
	}
	collect(schema, nil)
	return props, extra
}

// resolveSchemaRef follows local references by their last segment, as
// Python FastMCP's director does, and returns nil at a cycle or a
// reference to nothing.
func resolveSchemaRef(schema any, defs *object, active []string) (*object, []string) {
	for {
		o, ok := schema.(*object)
		if !ok {
			return nil, active
		}
		ref, ok := o.str("$ref")
		if !ok {
			return o, active
		}
		if slices.Contains(active, ref) {
			return nil, active
		}
		active = append(slices.Clone(active), ref)
		schema = defs.get(ref[strings.LastIndex(ref, "/")+1:])
	}
}

func schemaTypeIncludes(s *object, name string) bool {
	switch t := s.get("type").(type) {
	case string:
		return t == name
	case []any:
		return containsValue(t, name)
	}
	return false
}

// schemaIsObject reports whether a schema, or a branch of its
// composition, describes an object.
func schemaIsObject(schema any, defs *object, active []string) bool {
	s, active := resolveSchemaRef(schema, defs, active)
	if s.len() == 0 {
		return false
	}
	if schemaTypeIncludes(s, "object") || s.has("properties") || s.has("additionalProperties") {
		return true
	}
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		members, _ := s.list(k)
		if slices.ContainsFunc(members, func(m any) bool { return schemaIsObject(m, defs, active) }) {
			return true
		}
	}
	return false
}

// schemaIsArrayOfObjects reports whether a schema describes an array of
// objects that value fits: a composition that offers arrays of objects
// and of strings keeps a list of strings on the strings branch.
func schemaIsArrayOfObjects(schema any, defs *object, value []any, active []string) bool {
	s, active := resolveSchemaRef(schema, defs, active)
	if s.len() == 0 {
		return false
	}
	if schemaTypeIncludes(s, "array") {
		var items []any
		switch it := s.get("items").(type) {
		case []any:
			items = append(items, it...)
		case nil:
		default:
			items = append(items, it)
		}
		prefix, _ := s.list("prefixItems")
		items = append(items, prefix...)
		if slices.ContainsFunc(items, func(m any) bool { return schemaIsObject(m, defs, active) }) {
			return len(value) == 0 || slices.ContainsFunc(value, func(v any) bool { _, ok := v.(*object); return ok })
		}
		return false
	}
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		members, _ := s.list(k)
		if slices.ContainsFunc(members, func(m any) bool { return schemaIsArrayOfObjects(m, defs, value, active) }) {
			return true
		}
	}
	return false
}

var errMissingPathParams = errors.New("Missing required path parameters") //nolint:staticcheck // Python FastMCP returns this wording to clients.

// buildURL substitutes the path parameters into the path template and
// appends it to the base URL. Each value is percent-encoded, with "." too,
// and a value that decodes to a dot segment is refused, so an argument
// cannot change which path the request goes to.
func buildURL(r *route, base string, path *object) (string, error) {
	var missing []string
	for _, m := range pathTemplateParam.FindAllStringSubmatch(r.Path, -1) {
		if !path.has(m[1]) && !slices.Contains(missing, pyRepr(m[1])) {
			missing = append(missing, pyRepr(m[1]))
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("%w: {%s}", errMissingPathParams, strings.Join(missing, ", "))
	}
	urlPath := r.Path
	for _, name := range path.keyList() {
		placeholder := "{" + name + "}"
		if !strings.Contains(urlPath, placeholder) {
			continue
		}
		p := r.param("path", name)
		explode := p != nil && p.explode != nil && *p.explode
		value := path.get(name)
		segment, err := pathSegment(name, value, explode)
		if err != nil {
			return "", err
		}
		if p != nil && (p.style == "label" || p.style == "matrix") {
			if segment, err = restyle(name, value, segment, p.style, explode); err != nil {
				return "", err
			}
		}
		urlPath = strings.ReplaceAll(urlPath, placeholder, segment)
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(urlPath, "/"), nil
}
