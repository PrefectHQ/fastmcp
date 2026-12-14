package fastmcp

import (
	"cmp"
	"context"
	"encoding/hex"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/strargs"
)

// AddResourceTemplate registers a family of resources whose URIs match
// uriTemplate. The template may use two kinds of variable: {name} matches
// one path segment, and {name*} matches one or more segments, including the
// slashes between them. A name can use letters, digits, underscores,
// hyphens, dollar signs, and dot-separated segments. Each variable binds
// to the field of Params whose json name it is, and its value is
// percent-decoded before fn sees it. As in Python
// FastMCP, the query and fragment of a URI are not part of the match unless
// the template writes a literal "?" or "#".
//
// A read goes to the fixed resource registered at its URI, if there is one,
// and otherwise to the first template, in the order they were registered,
// that matches it and whose values pass the traversal check below.
//
// A value that contains a ".." segment that climbs above its start, starts
// with "/" or "\", names a drive such as "C:", or contains a NUL byte is
// refused, and so is a field that decodes from JSON, such as a []string,
// when any string inside it would be refused. A refused value makes the
// template not match, and when no other template does, the client gets the
// resource-not-found error. [ExemptParams] turns that check off for the
// named variables.
//
// Clients list the template exactly as it is written here. A template
// registered under a template string that is already registered replaces
// the earlier one, keeping its place in the order, and the server logs a
// warning, unless [WithOnDuplicate] says otherwise.
//
// AddResourceTemplate panics when the template uses any other RFC 6570
// expression, such as {+name} or {?a,b}, names a variable twice, has a
// variable with no field in Params or a field with no variable, or when
// [ExemptParams] names a variable the template does not have. Out is
// converted as in [AddResource].
func AddResourceTemplate[Params, Out any](s *Server, uriTemplate string,
	fn func(context.Context, Params) (Out, error), opts ...ResourceOption,
) {
	cfg := newResourceConfig(opts)
	cfg.mustBeValid("resource template", uriTemplate)
	tmpl, err := parseTemplate(uriTemplate)
	if err != nil {
		panic(fmt.Sprintf("fastmcp: resource template %q: %v", uriTemplate, err))
	}
	fields, err := strargs.Fields[Params]()
	if err != nil {
		panic(fmt.Sprintf("fastmcp: resource template %q: %v", uriTemplate, err))
	}
	if err := tmpl.bind(fields, cfg.exempt); err != nil {
		panic(fmt.Sprintf("fastmcp: resource template %q: %v", uriTemplate, err))
	}
	convert, mimeType := contentsFor[Out](uriTemplate, cfg.mimeType)

	registered := &mcp.ResourceTemplate{
		Name:        cmp.Or(cfg.name, uriTemplate),
		Title:       cfg.title,
		Description: cfg.description,
		MIMEType:    mimeType,
		URITemplate: tmpl.sdkForm,
		Meta:        cfg.wireMeta(),
		Annotations: cfg.resourceAnnotations,
		Icons:       cfg.icons,
	}
	route := &templateRoute{
		authored: uriTemplate,
		mimeType: mimeType,
		read: func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
			values, ok := tmpl.match(req.Params.URI)
			if !ok {
				return nil, false, nil
			}
			params, err := strargs.Decode[Params](values)
			if err != nil {
				return nil, true, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
			}
			if tmpl.unsafeFields(reflect.ValueOf(params)) {
				return nil, false, nil
			}
			res, err := readResource(ctx, s, req, mimeType, cfg.cache, convert, func(ctx context.Context) (Out, error) {
				return fn(ctx, params)
			})
			return res, true, err
		},
	}
	// Held until the component is registered, so that two adds of one key
	// cannot both pass admit.
	s.adding.Lock()
	defer s.adding.Unlock()
	if v := ComponentVersion(registered.Meta); v != "" {
		shown := *registered
		shown.URITemplate = uriTemplate
		matches := func(uri string) bool { _, ok := tmpl.match(uri); return ok }
		if s.versioned.add("resource template", uriTemplate, &versionEntry{version: v, def: &shown, checks: cfg.auth, read: s.templateRead(route), matches: matches, completers: cfg.completers}) {
			s.addCompleters("resource template", uriTemplate, cfg.completers, tmpl.vars)
			s.changed("resource template")
		}
		return
	}
	if !s.admit("resource template", uriTemplate) {
		return
	}
	s.addCompleters("resource template", uriTemplate, cfg.completers, tmpl.vars)
	s.register("resource template", uriTemplate)
	defer s.authorizeComponent("resource template", uriTemplate, cfg.auth, registered)()
	s.mu.Lock()
	s.addRoute(route)
	// Recorded before the SDK can list the template, so that no list shows
	// its SDK form.
	if tmpl.sdkForm != uriTemplate {
		s.advertised[tmpl.sdkForm] = advertisedTemplate{registered, uriTemplate}
	}
	s.mu.Unlock()
	// The SDK lists the template, but the dispatcher's readResource reads
	// it. The SDK calls this handler only for a URI that its own matcher
	// accepts and every template and provider refused.
	s.mcp.AddResourceTemplate(registered, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	})
	s.changed("resource template")
}

// A templateRoute reads the resources of one template.
type templateRoute struct {
	authored string
	mimeType string
	// read reads the resource at the request's URI, and reports false when
	// the template does not match it or refuses its values.
	read func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error)
}

// addRoute appends route, or replaces the route of the same template in
// place. The caller holds s.mu.
func (s *Server) addRoute(route *templateRoute) {
	i := slices.IndexFunc(s.routes, func(r *templateRoute) bool { return r.authored == route.authored })
	if i < 0 {
		s.routes = append(s.routes, route)
		return
	}
	s.routes[i] = route
}

// completeRead does to a template's result what the SDK does to the result
// of a handler it calls: it refuses a missing result, applies the cache
// settings, and fills in each content block's URI and MIME type.
func (s *Server) completeRead(res *mcp.ReadResourceResult, err error, uri, mimeType string) (mcp.Result, error) {
	if err != nil {
		return nil, err
	}
	if res == nil || res.Contents == nil && res.RequestState == "" {
		return nil, fmt.Errorf("reading resource %s: read handler returned nil information", uri)
	}
	res.Cacheable = s.resolveCacheable(res.Cacheable)
	for _, c := range res.Contents {
		c.URI = cmp.Or(c.URI, uri)
		c.MIMEType = cmp.Or(c.MIMEType, mimeType)
	}
	return res, nil
}

// advertisedTemplate is a template registered with the SDK under a form the
// SDK accepts, and the form its author wrote.
type advertisedTemplate struct {
	registered *mcp.ResourceTemplate
	authored   string
}

// advertiseTemplates makes resources/templates/list show each template as
// its author wrote it, in place of the form the SDK accepted. It compares
// pointers as well as forms, because the SDK lists the value it was given,
// and a template registered through MCP under the same form replaces ours.
func (s *Server) advertiseTemplates(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if list, ok := res.(*mcp.ListResourceTemplatesResult); ok {
			s.mu.Lock()
			defer s.mu.Unlock()
			for i, t := range list.ResourceTemplates {
				if a, ok := s.advertised[t.URITemplate]; ok && a.registered == t {
					shown := *t
					shown.URITemplate = a.authored
					list.ResourceTemplates[i] = &shown
				}
			}
		}
		return res, err
	}
}

// uriTemplate is a parsed resource template.
type uriTemplate struct {
	// sdkForm is the template registered with the SDK, which lists it. The
	// SDK refuses a hyphen in a variable name, so each one is written
	// %2D, which RFC 6570 allows.
	sdkForm string
	// pattern extracts the raw values, one group per variable in order.
	// The SDK's own matcher is not used for this because it loses
	// variables.
	pattern *regexp.Regexp
	vars    []string
	// screened lists the variables the traversal screen checks, and
	// screenedFields the index of each one's field in Params.
	screened       []string
	screenedFields [][]int
	// hasQuery and hasFragment record a literal "?" or "#" in the
	// template, which makes the query or fragment part of the match.
	hasQuery, hasFragment bool
}

var (
	templateExpr = regexp.MustCompile(`\{([^{}]*)\}`)
	templateVar  = regexp.MustCompile(`^([A-Za-z0-9_$-]+(?:\.[A-Za-z0-9_$-]+)*)(\*?)$`)
)

func parseTemplate(raw string) (*uriTemplate, error) {
	t := &uriTemplate{}
	var pattern, sdkForm strings.Builder
	last := 0
	for _, loc := range templateExpr.FindAllStringSubmatchIndex(raw, -1) {
		if err := t.addLiteral(raw[last:loc[0]], &pattern, &sdkForm); err != nil {
			return nil, err
		}

		expr := raw[loc[2]:loc[3]]
		m := templateVar.FindStringSubmatch(expr)
		if m == nil {
			return nil, fmt.Errorf("{%s} is not supported; write {name} or {name*}", expr)
		}
		name, wildcard := m[1], m[2] == "*"
		if slices.Contains(t.vars, name) {
			return nil, fmt.Errorf("variable %q appears twice", name)
		}
		t.vars = append(t.vars, name)
		if wildcard {
			pattern.WriteString("(.+)")
		} else {
			pattern.WriteString("([^/]+)")
		}
		sdkName := strings.NewReplacer("-", "%2D", "$", "%24").Replace(name)
		sdkForm.WriteString("{" + sdkName + m[2] + "}")
		last = loc[1]
	}
	if err := t.addLiteral(raw[last:], &pattern, &sdkForm); err != nil {
		return nil, err
	}
	t.pattern = regexp.MustCompile("^" + pattern.String() + "$")
	t.sdkForm = sdkForm.String()
	return t, nil
}

// addLiteral appends literal template text, which must match itself.
func (t *uriTemplate) addLiteral(literal string, pattern, sdkForm *strings.Builder) error {
	if strings.ContainsAny(literal, "{}") {
		return fmt.Errorf("unbalanced brace in %q", literal)
	}
	pattern.WriteString(regexp.QuoteMeta(literal))
	sdkForm.WriteString(literal)
	t.hasQuery = t.hasQuery || strings.Contains(literal, "?")
	t.hasFragment = t.hasFragment || strings.Contains(literal, "#")
	return nil
}

// bind checks that the variables and the fields of Params are the same
// names, and records which variables the traversal screen checks.
func (t *uriTemplate) bind(fields []strargs.Field, exempt []string) error {
	for _, f := range fields {
		if !slices.Contains(t.vars, f.Name) {
			return fmt.Errorf("field %q has no variable", f.Name)
		}
	}
	for _, v := range t.vars {
		if !slices.ContainsFunc(fields, func(f strargs.Field) bool { return f.Name == v }) {
			return fmt.Errorf("variable %q has no field", v)
		}
	}
	for _, name := range exempt {
		if !slices.Contains(t.vars, name) {
			return fmt.Errorf("ExemptParams names %q, which is not a variable", name)
		}
	}
	t.screened = slices.DeleteFunc(slices.Clone(t.vars), func(v string) bool { return slices.Contains(exempt, v) })
	for _, f := range fields {
		if slices.Contains(t.screened, f.Name) {
			t.screenedFields = append(t.screenedFields, f.Index)
		}
	}
	return nil
}

// match returns the percent-decoded value of each variable, and false when
// uri does not match or a screened value fails the traversal screen. As in
// Python FastMCP, the fragment and query are not part of the match unless
// the template writes a literal "#" or "?".
func (t *uriTemplate) match(uri string) (map[string]string, bool) {
	if !t.hasFragment {
		uri, _, _ = strings.Cut(uri, "#")
	}
	if !t.hasQuery {
		uri, _, _ = strings.Cut(uri, "?")
	}
	m := t.pattern.FindStringSubmatch(uri)
	if m == nil {
		return nil, false
	}
	values := make(map[string]string, len(t.vars))
	for i, name := range t.vars {
		values[name] = unquote(m[i+1])
	}
	for _, name := range t.screened {
		if unsafePath(values[name]) {
			return nil, false
		}
	}
	return values, true
}

// unquote decodes each %XX escape and leaves a "%" that does not start one
// as it is, as Python's urllib.parse.unquote does.
// unsafeFields reports whether a screened field of params, the decoded
// Params value, holds a string that fails the traversal screen. Screening
// the raw value is not enough, because a field that decodes from JSON can
// spell ".." as ["..",".."] or "\u002e\u002e".
func (t *uriTemplate) unsafeFields(params reflect.Value) bool {
	return slices.ContainsFunc(t.screenedFields, func(index []int) bool {
		return unsafeValue(params.FieldByIndex(index))
	})
}

// unsafeValue reports whether any string in v, including the keys of a
// map, fails the traversal screen.
func unsafeValue(v reflect.Value) bool {
	//nolint:exhaustive // no other kind holds a string
	switch v.Kind() {
	case reflect.String:
		return unsafePath(v.String())
	case reflect.Pointer, reflect.Interface:
		return !v.IsNil() && unsafeValue(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if unsafeValue(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		for key, value := range v.Seq2() {
			if unsafeValue(key) || unsafeValue(value) {
				return true
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if unsafeValue(v.Field(i)) {
				return true
			}
		}
	}
	return false
}

func unquote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if decoded, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				b.Write(decoded)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// unsafePath applies Python FastMCP's three traversal checks: a NUL byte,
// a ".." segment that climbs above where the value starts, and an
// absolute path. Both "/" and "\" separate segments, because a value can
// reach a Windows path.
func unsafePath(v string) bool {
	if strings.ContainsRune(v, 0) {
		return true
	}
	depth := 0
	for part := range strings.SplitSeq(strings.ReplaceAll(v, `\`, "/"), "/") {
		switch part {
		case "..":
			depth--
			if depth < 0 {
				return true
			}
		case "", ".":
		default:
			depth++
		}
	}
	return isAbsolutePath(v)
}

// isAbsolutePath reports a POSIX absolute path, a Windows root-relative or
// UNC path, or a Windows drive path such as "C:\x" or "C:x". A value like
// "x:y" counts as a drive path too, which is what ExemptParams is for.
func isAbsolutePath(v string) bool {
	if strings.HasPrefix(v, "/") || strings.HasPrefix(v, `\`) {
		return true
	}
	return len(v) >= 2 && v[1] == ':' && isASCIILetter(v[0])
}

func isASCIILetter(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
