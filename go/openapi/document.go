package openapi

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// maxDocumentSize bounds the document a provider reads, as a guard against
// a document fetched from somewhere the program does not control.
const maxDocumentSize = 32 << 20

// maxRefHops bounds a chain of references, such as a parameter that refers
// to a parameter that refers to another, so a cycle fails instead of
// looping.
const maxRefHops = 64

// A document is an OpenAPI document as JSON values in document order.
type document struct {
	root    *object
	version string
}

// parseDocument checks data with kin-openapi, the parser the Go OpenAPI
// ecosystem shares, and reads it again as ordered JSON values, from which
// the components are built. The loader resolves references within the
// document. Ordered JSON preserves the declaration order when several
// operations have the same name or a body offers several media types.
func parseDocument(data []byte) (*document, error) {
	if len(data) > maxDocumentSize {
		return nil, fmt.Errorf("the document is larger than %d bytes", maxDocumentSize)
	}
	value, err := decode(data)
	if err != nil {
		return nil, fmt.Errorf("the document is not JSON: %w", err)
	}
	root, ok := value.(*object)
	if !ok {
		return nil, errors.New("the document is not a JSON object")
	}
	version, _ := root.str("openapi")
	switch version {
	case "3.0.0", "3.0.1", "3.0.2", "3.0.3", "3.0.4", "3.1.0", "3.1.1", "3.1.2":
	default:
		return nil, fmt.Errorf("the document's openapi version is %q; only OpenAPI 3.0 and 3.1 are supported", version)
	}
	info, _ := root.obj("info")
	_, hasTitle := info.str("title")
	_, hasVersion := info.str("version")
	if !hasTitle || !hasVersion {
		return nil, errors.New("invalid OpenAPI document: info.title and info.version are required")
	}
	if strings.HasPrefix(version, "3.0.") {
		paths, ok := root.obj("paths")
		if !ok {
			return nil, errors.New("invalid OpenAPI document: paths is required")
		}
		for _, path := range paths.keyList() {
			item, ok := paths.obj(path)
			if !ok {
				return nil, fmt.Errorf("invalid OpenAPI document: path %s is not an object", path)
			}
			for _, method := range httpMethods {
				if operation, ok := item.obj(method); ok {
					if _, ok := operation.obj("responses"); !ok {
						return nil, fmt.Errorf("invalid OpenAPI document: %s %s requires responses", strings.ToUpper(method), path)
					}
				}
			}
		}
	}
	if err := loadDocument(data, root, maxDocumentSize); err != nil {
		return nil, fmt.Errorf("invalid OpenAPI document: %w", err)
	}
	return &document{root: root, version: version}, nil
}

// errExternalRef is the error of a reference outside the document.
var errExternalRef = errors.New("external or non-local reference not supported")

// pointer returns the value a local reference such as
// "#/components/parameters/limit" names, and false when there is none.
func (d *document) pointer(ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	return d.root.pointer(strings.Trim(ref, "#/"))
}

// pointer walks the path segments below an object. A numeric segment can
// select a schema in a composition array, such as Pet/oneOf/0.
func (o *object) pointer(path string) (any, bool) {
	var node any = o
	for _, segment := range strings.Split(path, "/") {
		key := unescapePointer(segment)
		switch n := node.(type) {
		case *object:
			if !n.has(key) {
				return nil, false
			}
			node = n.get(key)
		case []any:
			i, ok := listIndex(key, len(n))
			if !ok {
				return nil, false
			}
			node = n[i]
		default:
			return nil, false
		}
	}
	return node, true
}

// unescapePointer decodes one segment of a JSON pointer in a URI
// fragment: percent-encoding, then ~1 and ~0.
func unescapePointer(segment string) string {
	if s, err := url.PathUnescape(segment); err == nil {
		segment = s
	}
	return strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
}

// resolve follows v's reference, and the references of what it names,
// until it reaches an object that is not a reference. A value that is not
// a reference is returned as it is. A schema can constrain the same
// instance through both a reference and local properties. Its caller
// needs both when combining the input schemas.
func (d *document) resolve(v any, keepSchemaConstraints bool) (any, error) {
	for range maxRefHops {
		o, ok := v.(*object)
		if !ok {
			return v, nil
		}
		ref, ok := o.str("$ref")
		if !ok {
			return v, nil
		}
		if !strings.HasPrefix(ref, "#/") {
			return nil, fmt.Errorf("%w: %s", errExternalRef, ref)
		}
		target, found := d.pointer(ref)
		if !found {
			return nil, fmt.Errorf("reference %s names nothing in the document", ref)
		}
		if keepSchemaConstraints && hasRefConstraints(o) {
			return v, nil
		}
		v = target
	}
	return nil, fmt.Errorf("a chain of more than %d references", maxRefHops)
}

// hasRefConstraints reports whether a reference has schema keywords
// beside it. The OpenAPI Reference Object can supply its own description
// and summary without changing the referenced schema.
func hasRefConstraints(o *object) bool {
	for _, key := range o.keyList() {
		if key != "$ref" && key != "summary" && key != "description" && !strings.HasPrefix(key, "x-") {
			return true
		}
	}
	return false
}

// componentSchemas returns the document's component schemas, each with
// its references rewritten to #/$defs/, as Python FastMCP's parser keeps
// them. A component that is a reference to another is replaced by the
// schema it names.
func (d *document) componentSchemas() (*object, error) {
	out := newObject()
	components, _ := d.root.obj("components")
	if components == nil {
		return out, nil
	}
	schemas, _ := components.obj("schemas")
	if schemas == nil {
		return out, nil
	}
	for _, name := range schemas.keyList() {
		schema, err := d.schemaValue(schemas.get(name))
		if err != nil {
			return nil, err
		}
		out.set(name, schema)
	}
	return out, nil
}

// schemaValue returns a schema as Python FastMCP's parser extracts one:
// a reference at the top is resolved, null values are dropped where
// openapi-pydantic's Schema model would drop them, and references inside
// are rewritten from #/components/schemas/ to #/$defs/.
func (d *document) schemaValue(v any) (*object, error) {
	resolved, err := d.resolve(v, true)
	if err != nil {
		return nil, err
	}
	o, ok := resolved.(*object)
	if !ok {
		return newObject(), nil
	}
	return replaceRefsWithDefs(dropNulls(o)), nil
}
