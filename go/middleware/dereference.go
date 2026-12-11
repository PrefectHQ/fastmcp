package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// Inlining a $ref copies its target, so an acyclic reference graph can
// expand to many times its own size. A schema is inlined only when the
// result stays within these limits; Python FastMCP's are the same.
const (
	maxInlinedNodes = 100_000
	maxInlinedDepth = 128
	maxInlinedText  = 5_000_000
	maxRefHops      = 32
)

var errCannotInline = errors.New("the schema's references cannot be inlined")

// dataKeywords hold instance data, not schemas: a $ref key inside them is
// data, and they are copied as they are.
var dataKeywords = map[string]bool{"default": true, "const": true, "examples": true, "enum": true}

// schemaMapKeywords hold a map from names to schemas, so the keys of the
// map are names, not keywords.
var schemaMapKeywords = map[string]bool{
	"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true,
}

// DereferenceRefsMiddleware inlines the $ref pointers in the input and
// output schemas of the tools in tools/list, so each schema is
// self-contained, and removes the schema's $defs. Some clients, such as VS
// Code Copilot, do not handle $ref. It is Python FastMCP's
// DereferenceRefsMiddleware, which Python adds by default; a server here
// adds it only when you do.
//
// A reference keeps the keywords written beside it, such as description or
// default, and they win over the target's. Only references that start
// with # are followed; any other $ref is removed, so a schema from an
// untrusted server cannot make anything fetch a URL. A schema that refers to
// itself, or that would grow past 100,000 nodes, 128 levels, or 5 million
// characters when inlined, keeps its $defs and has only a $ref at its root
// resolved. An OpenAPI discriminator beside anyOf or oneOf is removed, as its
// mapping points at the $defs that are gone, and the tag property becomes
// required in each variant.
//
// Resource templates and prompts have no schema in Go, so only tools change.
// The middleware copies each tool it changes and the list that holds
// them; the list it gets may be shared.
//
// Inlining a schema can be expensive when its references expand to the size
// limits, so the middleware remembers the result for each distinct schema.
// The remembered schemas are shared between responses and are never changed.
type DereferenceRefsMiddleware struct {
	fastmcp.BaseMiddleware

	mu    sync.Mutex
	cache map[[sha256.Size]byte]dereferenced
}

// dereferenced is the remembered outcome for one schema.
type dereferenced struct {
	schema  any
	changed bool
}

// maxCachedSchemas bounds the cache. A full cache is emptied, which only
// costs the work of inlining again.
const maxCachedSchemas = 1024

// NewDereferenceRefsMiddleware returns a [DereferenceRefsMiddleware].
func NewDereferenceRefsMiddleware() *DereferenceRefsMiddleware {
	return &DereferenceRefsMiddleware{cache: map[[sha256.Size]byte]dereferenced{}}
}

// OnListTools inlines the references in the schemas of the listed tools.
func (m *DereferenceRefsMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	var tools []*mcp.Tool
	for i, t := range res.Tools {
		input, inputChanged := m.dereference(t.InputSchema)
		output, outputChanged := m.dereference(t.OutputSchema)
		if !inputChanged && !outputChanged {
			continue
		}
		if tools == nil {
			tools = make([]*mcp.Tool, len(res.Tools))
			copy(tools, res.Tools)
		}
		changed := *t
		changed.InputSchema, changed.OutputSchema = input, output
		tools[i] = &changed
	}
	if tools == nil {
		return res, nil
	}
	out := *res
	out.Tools = tools
	return &out, nil
}

// dereference returns the schema with its references inlined, and whether
// it changed. A schema with no $ref or $defs is returned as it is.
func (m *DereferenceRefsMiddleware) dereference(schema any) (any, bool) {
	if schema == nil {
		return schema, false
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return schema, false
	}
	key := sha256.Sum256(data)
	m.mu.Lock()
	remembered, ok := m.cache[key]
	m.mu.Unlock()
	if !ok {
		remembered = dereferenced{schema, false}
		var tree map[string]any
		if json.Unmarshal(data, &tree) == nil && (hasRef(tree) || tree["$defs"] != nil) {
			remembered = dereferenced{inlineRefs(tree), true}
		}
		m.mu.Lock()
		if len(m.cache) >= maxCachedSchemas {
			clear(m.cache)
		}
		m.cache[key] = remembered
		m.mu.Unlock()
	}
	if !remembered.changed {
		return schema, false
	}
	return remembered.schema, true
}

// hasRef reports whether a $ref key appears anywhere in v.
func hasRef(v any) bool {
	switch n := v.(type) {
	case map[string]any:
		if _, ok := n["$ref"]; ok {
			return true
		}
		for _, child := range n {
			if hasRef(child) {
				return true
			}
		}
	case []any:
		for _, child := range n {
			if hasRef(child) {
				return true
			}
		}
	}
	return false
}

// inlineRefs returns the schema with local references inlined, or with only
// its root reference resolved when it cannot be inlined within the limits.
func inlineRefs(tree map[string]any) map[string]any {
	tree = object(stripRemoteRefs(tree))
	in := &inliner{root: tree, active: map[string]bool{}}
	inlined, err := in.schema(tree, 0)
	result, isObject := inlined.(map[string]any)
	if err != nil || !isObject {
		return resolveRootRef(tree)
	}
	delete(result, "$defs")
	result = object(stripDiscriminator(result))
	if textLength(result) > maxInlinedText {
		return resolveRootRef(tree)
	}
	return result
}

// stripRemoteRefs returns a copy of the schema v without the $ref values
// that do not start with #. Instance data is copied as it is.
func stripRemoteRefs(v any) any {
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			switch ref, isString := child.(string); {
			case k == "$ref" && isString && !strings.HasPrefix(ref, "#"):
			case dataKeywords[k]:
				out[k] = copyData(child)
			case schemaMapKeywords[k]:
				out[k] = mapNames(child, stripRemoteRefs)
			default:
				out[k] = stripRemoteRefs(child)
			}
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = stripRemoteRefs(child)
		}
		return out
	}
	return v
}

// mapNames applies f to each value of v when it is a map from names to
// schemas, and copies it as data otherwise.
func mapNames(v any, f func(any) any) any {
	named, ok := v.(map[string]any)
	if !ok {
		return copyData(v)
	}
	out := make(map[string]any, len(named))
	for name, sub := range named {
		out[name] = f(sub)
	}
	return out
}

// An inliner copies a schema, replacing each local $ref with a copy of its
// target.
type inliner struct {
	root   map[string]any
	nodes  int
	active map[string]bool
}

// schema returns a copy of v, which sits where a schema does, with its
// references inlined.
func (in *inliner) schema(v any, depth int) (any, error) {
	if depth > maxInlinedDepth {
		return nil, errCannotInline
	}
	in.nodes++
	if in.nodes > maxInlinedNodes {
		return nil, errCannotInline
	}
	switch n := v.(type) {
	case map[string]any:
		return in.object(n, depth)
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			c, err := in.schema(child, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	}
	return v, nil
}

func (in *inliner) object(n map[string]any, depth int) (any, error) {
	out := make(map[string]any, len(n))
	for k, child := range n {
		switch {
		case k == "$ref", k == "$defs" && depth == 0:
			// A reference is replaced below, and the root's definitions are
			// dropped, after any reference has read them.
		case dataKeywords[k]:
			out[k] = copyData(child)
		case schemaMapKeywords[k]:
			named, ok := child.(map[string]any)
			if !ok {
				out[k] = copyData(child)
				continue
			}
			copied := make(map[string]any, len(named))
			for name, sub := range named {
				c, err := in.schema(sub, depth+2)
				if err != nil {
					return nil, err
				}
				copied[name] = c
			}
			out[k] = copied
		default:
			c, err := in.schema(child, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
	}
	ref, isRef := n["$ref"].(string)
	if !isRef {
		return out, nil
	}
	if in.active[ref] {
		return nil, errCannotInline
	}
	target, err := resolvePointer(in.root, ref)
	if err != nil {
		return nil, err
	}
	in.active[ref] = true
	defer delete(in.active, ref)
	inlined, err := in.schema(target, depth+1)
	if err != nil {
		return nil, err
	}
	body, isObject := inlined.(map[string]any)
	if !isObject {
		if len(out) == 0 {
			return inlined, nil
		}
		return nil, errCannotInline
	}
	// Keywords beside the reference win over the target's.
	for k, v := range out {
		body[k] = v
	}
	return body, nil
}

// copyData returns a copy of instance data, which is not a schema.
func copyData(v any) any {
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			out[k] = copyData(child)
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = copyData(child)
		}
		return out
	}
	return v
}

// resolvePointer walks a local reference's JSON pointer through root. A
// pointer that reaches a node that is itself a local reference continues
// through that reference's target, as jsonref does, for a bounded number
// of hops.
func resolvePointer(root map[string]any, ref string) (any, error) {
	hops := 0
	return pointerWalk(root, ref, &hops)
}

func pointerWalk(root map[string]any, ref string, hops *int) (any, error) {
	fragment, err := url.PathUnescape(strings.TrimPrefix(strings.TrimPrefix(ref, "#"), "/"))
	if err != nil {
		return nil, errCannotInline
	}
	var node any = root
	if fragment == "" {
		return node, nil
	}
	for i, part := range strings.Split(fragment, "/") {
		// The root is never followed, so a $ref at the root does not
		// redirect the pointers into its own $defs.
		for i > 0 {
			obj, isObject := node.(map[string]any)
			inner, isRef := obj["$ref"].(string)
			if !isObject || !isRef || !strings.HasPrefix(inner, "#") {
				break
			}
			*hops++
			if *hops > maxRefHops {
				return nil, errCannotInline
			}
			if node, err = pointerWalk(root, inner, hops); err != nil {
				return nil, err
			}
		}
		key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch n := node.(type) {
		case map[string]any:
			child, ok := n[key]
			if !ok {
				return nil, errCannotInline
			}
			node = child
		case []any:
			i, convErr := strconv.Atoi(key)
			if convErr != nil || i < 0 || i >= len(n) {
				return nil, errCannotInline
			}
			node = n[i]
		default:
			return nil, errCannotInline
		}
	}
	return node, nil
}

// resolveRootRef resolves a $ref at the root of a schema that has no type,
// keeping the schema's $defs for the references inside the target. The
// schema's own keywords win over the target's. A chain of definitions that
// are only a $ref is followed to the first with content of its own.
func resolveRootRef(schema map[string]any) map[string]any {
	ref, ok := schema["$ref"].(string)
	if _, typed := schema["type"]; typed || !ok || !strings.HasPrefix(ref, "#") {
		return schema
	}
	resolved := make(map[string]any, len(schema))
	for k, v := range schema {
		if k != "$ref" {
			resolved[k] = v
		}
	}
	visited := map[string]bool{}
	for range maxRefHops {
		if visited[ref] {
			return schema
		}
		visited[ref] = true
		target, err := resolvePointer(schema, ref)
		body, isObject := target.(map[string]any)
		if err != nil || !isObject || isRootPointer(ref) {
			return schema
		}
		next, _ := body["$ref"].(string)
		_, typed := body["type"]
		alias := !typed && strings.HasPrefix(next, "#")
		merged := make(map[string]any, len(body)+len(resolved))
		for k, v := range body {
			if !alias || k != "$ref" {
				merged[k] = v
			}
		}
		for k, v := range resolved {
			merged[k] = v
		}
		resolved = merged
		if !alias {
			return resolved
		}
		ref = next
	}
	return schema
}

// stripDiscriminator returns a copy of v without the discriminator keyword
// that sits beside anyOf or oneOf, with the tag property required in each
// variant. A property named discriminator is left alone.
func stripDiscriminator(v any) any {
	switch n := v.(type) {
	case map[string]any:
		_, anyOf := n["anyOf"]
		_, oneOf := n["oneOf"]
		strip := n["discriminator"] != nil && (anyOf || oneOf)
		if strip {
			n = requireDiscriminatorProperty(n)
		}
		out := make(map[string]any, len(n))
		for k, child := range n {
			switch {
			case k == "discriminator" && strip:
			case dataKeywords[k]:
				out[k] = copyData(child)
			case schemaMapKeywords[k]:
				out[k] = mapNames(child, stripDiscriminator)
			default:
				out[k] = stripDiscriminator(child)
			}
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = stripDiscriminator(child)
		}
		return out
	}
	return v
}

// requireDiscriminatorProperty returns a copy of n with the discriminator's
// propertyName added to the required list of each anyOf and oneOf variant,
// so a payload without the tag still fails the schema.
func requireDiscriminatorProperty(n map[string]any) map[string]any {
	discriminator, _ := n["discriminator"].(map[string]any)
	property, ok := discriminator["propertyName"].(string)
	if !ok {
		return n
	}
	out := make(map[string]any, len(n))
	for k, v := range n {
		out[k] = v
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		variants, ok := n[key].([]any)
		if !ok {
			continue
		}
		required := make([]any, len(variants))
		for i, variant := range variants {
			required[i] = requireProperty(variant, property)
		}
		out[key] = required
	}
	return out
}

// requireProperty returns a copy of a variant schema with property in its
// required list.
func requireProperty(variant any, property string) any {
	schema, ok := variant.(map[string]any)
	if !ok {
		return variant
	}
	out := make(map[string]any, len(schema)+1)
	for k, v := range schema {
		out[k] = v
	}
	switch required := schema["required"].(type) {
	case nil:
		out["required"] = []any{property}
	case []any:
		if !containsValue(required, property) {
			out["required"] = append(append([]any{}, required...), property)
		}
	}
	return out
}

func containsValue(list []any, v any) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// textLength returns the number of characters in the keys and strings of v.
func textLength(v any) int {
	switch n := v.(type) {
	case map[string]any:
		total := 0
		for k, child := range n {
			total += len(k) + textLength(child)
		}
		return total
	case []any:
		total := 0
		for _, child := range n {
			total += textLength(child)
		}
		return total
	case string:
		return len(n)
	}
	return 1
}

// isRootPointer reports whether ref points at the whole document.
func isRootPointer(ref string) bool {
	return ref == "#" || ref == "#/"
}

// object returns v as a map, which the copying functions above guarantee
// when they are given a map.
func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
