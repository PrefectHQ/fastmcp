package openapi

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// maxCompositionMembers bounds the work of collecting a schema's allOf
// members, as Python FastMCP bounds it, so a document whose compositions
// multiply cannot stall the server.
const maxCompositionMembers = 100_000

var errTooManyMembers = errors.New("schema composition has too many members")

// allOfMembers returns the schemas that schema is made of, through local
// references and allOf, in the order a property merge reads them: a
// member that appears twice keeps its last position. It is Python
// FastMCP's _allof_members, which reuses the result of a definition
// reached by several paths, so that a diamond of references costs once.
func allOfMembers(schema, defs *object) ([]*object, error) {
	c := &memberCollector{defs: defs, cached: map[*object]cachedMembers{}, active: map[string]bool{}}
	members, _, _, err := c.collect(schema, nil)
	return members, err
}

type cachedMembers struct {
	members []*object
	deps    []string
}

type memberCollector struct {
	defs                     *object
	cached                   map[*object]cachedMembers
	active                   map[string]bool
	retained, visits, merged int
}

// activeKey identifies a node reached with a set of references already
// followed, which is what makes a cycle.
func activeKey(node *object, refs []string) string {
	return fmt.Sprintf("%p|%s", node, strings.Join(refs, "\x00"))
}

// collect returns node's members, the definitions it depends on, and
// whether the result depends on the references being followed, which a
// cut cycle does.
func (c *memberCollector) collect(node *object, refs []string) ([]*object, []string, bool, error) {
	c.visits++
	if c.visits > maxCompositionMembers {
		return nil, nil, false, errTooManyMembers
	}
	key := activeKey(node, refs)
	if c.active[key] {
		return []*object{node}, nil, true, nil
	}
	if hit, ok := c.cached[node]; ok && !intersects(refs, hit.deps) {
		return hit.members, hit.deps, false, nil
	}
	c.active[key] = true
	var members []*object
	var deps []string
	contextual := false
	appendMembers := func(items []*object) error {
		c.merged += len(items)
		if c.merged > maxCompositionMembers {
			return errTooManyMembers
		}
		for _, item := range items {
			members = slices.DeleteFunc(members, func(m *object) bool { return m == item })
			members = append(members, item)
		}
		return nil
	}

	type child struct {
		node *object
		refs []string
	}
	var children []child
	var trailing []*object
	var referenced *object
	name := ""
	if ref, ok := node.str("$ref"); ok {
		for _, prefix := range []string{defsPrefix, componentsPrefix} {
			if rest, found := strings.CutPrefix(ref, prefix); found {
				name = rest
				deps = addName(deps, name)
				if slices.Contains(refs, name) {
					contextual = true
				} else {
					referenced, _ = resolveDefinitionPointer(c.defs, name).(*object)
				}
				break
			}
		}
	}
	allOf, hasAllOf := node.list("allOf")
	switch {
	case referenced != nil:
		children = append(children, child{referenced, addName(slices.Clone(refs), name)})
		if siblings := node.without("$ref"); siblings.len() > 0 {
			children = append(children, child{siblings, refs})
		}
	case hasAllOf:
		for _, m := range allOf {
			if o, ok := m.(*object); ok {
				children = append(children, child{o, refs})
			}
		}
		if siblings := node.without("allOf"); siblings.len() > 0 {
			trailing = append(trailing, siblings)
		}
	default:
		trailing = append(trailing, node)
	}
	for _, ch := range children {
		items, childDeps, childContextual, err := c.collect(ch.node, ch.refs)
		if err != nil {
			return nil, nil, false, err
		}
		c.merged += len(childDeps)
		if err := appendMembers(items); err != nil {
			return nil, nil, false, err
		}
		for _, d := range childDeps {
			deps = addName(deps, d)
		}
		contextual = contextual || childContextual
	}
	if err := appendMembers(trailing); err != nil {
		return nil, nil, false, err
	}
	delete(c.active, key)
	c.retained += len(members) + len(deps)
	if c.retained > maxCompositionMembers {
		return nil, nil, false, errTooManyMembers
	}
	if !contextual {
		c.cached[node] = cachedMembers{members, deps}
	}
	return members, deps, contextual, nil
}

// addName adds name to the sorted set names.
func addName(names []string, name string) []string {
	i, found := slices.BinarySearch(names, name)
	if found {
		return names
	}
	return slices.Insert(names, i, name)
}

func intersects(a, b []string) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// mergeableObjectKeywords are the keywords that merging a schema into
// properties and required represents, or that only annotate. A
// discriminator's oneOf is flattened with it.
var mergeableObjectKeywords = map[string]bool{
	"type": true, "properties": true, "required": true, "title": true,
	"description": true, "example": true, "examples": true, "deprecated": true,
	"discriminator": true, "oneOf": true,
}

// isMergeableObject reports whether flattening schema into properties and
// required loses nothing: any other keyword, such as anyOf, not, or
// additionalProperties, would vanish from the merged schema.
func isMergeableObject(schema *object) bool {
	if t, ok := schema.vals["type"]; ok && t != "object" {
		return false
	}
	for _, k := range schema.keyList() {
		if !mergeableObjectKeywords[k] {
			return false
		}
	}
	if !schema.has("oneOf") {
		return true
	}
	d, ok := schema.obj("discriminator")
	if !ok {
		return false
	}
	_, named := d.str("propertyName")
	_, mapped := d.obj("mapping")
	return named && mapped
}

// refIsMergeableObject reports whether schema's $ref, if it has one, can be
// dropped by a property merge. A composition too large to collect cannot.
func refIsMergeableObject(schema, defs *object) bool {
	ref, ok := schema.vals["$ref"]
	if !ok {
		return true
	}
	members, err := allOfMembers(objectOf("$ref", ref), defs)
	if err != nil {
		return false
	}
	for _, m := range members {
		if !isMergeableObject(m) {
			return false
		}
	}
	return true
}

// discriminatorTargetName resolves a discriminator mapping value, which
// is a schema name or a reference, to a local schema name, and returns ""
// when it names none.
func discriminatorTargetName(target string) string {
	for _, prefix := range []string{defsPrefix, componentsPrefix} {
		if rest, ok := strings.CutPrefix(target, prefix); ok {
			return rest
		}
	}
	if strings.HasPrefix(target, "#") || strings.Contains(target, "/") {
		return ""
	}
	return target
}

// flattenDiscriminatorSubtypes returns schema's properties with the fields
// of each subtype its discriminator mapping names merged in as optional,
// and the accepted values written on the discriminator property. It
// returns nil when schema has no usable mapping. Python FastMCP flattens
// subtypes this way because models fill in a top-level oneOf poorly, and
// the API still validates the variant.
func flattenDiscriminatorSubtypes(schema, defs *object) *object {
	d, ok := schema.obj("discriminator")
	if !ok {
		return nil
	}
	propertyName, ok := d.str("propertyName")
	if !ok {
		return nil
	}
	mapping, ok := d.obj("mapping")
	if !ok {
		return nil
	}
	own, _ := schema.obj("properties")
	if own == nil {
		own = newObject()
	}
	alternatives := newObject()
	var values, variants []string
	for _, value := range mapping.keyList() {
		target, isString := mapping.get(value).(string)
		if !isString {
			continue
		}
		name := discriminatorTargetName(target)
		subtype, found := defs.get(name).(*object)
		if name == "" || !found {
			continue
		}
		members, err := allOfMembers(subtype, defs)
		if err != nil {
			continue
		}
		var fields []string
		for _, m := range members {
			props, _ := m.obj("properties")
			if props == nil {
				continue
			}
			for _, prop := range props.keyList() {
				if own.has(prop) {
					continue
				}
				if !slices.Contains(fields, prop) {
					fields = append(fields, prop)
				}
				seen, _ := alternatives.get(prop).([]any)
				if !containsValue(seen, props.get(prop)) {
					alternatives.set(prop, append(seen, props.get(prop)))
				}
			}
		}
		values = append(values, pyRepr(value))
		if len(fields) > 0 {
			variants = append(variants, pyRepr(value)+" uses "+strings.Join(fields, ", "))
		}
	}
	if len(values) == 0 {
		return nil
	}
	properties := own.clone()
	for _, prop := range alternatives.keyList() {
		schemas, _ := alternatives.list(prop)
		if len(schemas) == 1 {
			properties.set(prop, schemas[0])
		} else {
			properties.set(prop, objectOf("anyOf", schemas))
		}
	}
	note := "Selects the variant. Accepted values: " + strings.Join(values, ", ") + "."
	if len(variants) > 0 {
		note += " " + strings.Join(variants, "; ") + ". Send only the fields belonging to the selected variant."
	}
	tag, ok := properties.get(propertyName).(*object)
	if !ok {
		tag = objectOf("type", "string")
	}
	tag = tag.clone()
	if existing := tag.get("description"); truthy(existing) {
		note = fmt.Sprint(existing) + " " + note
	}
	tag.set("description", note)
	properties.set(propertyName, tag)
	return properties
}

// pyRepr writes a string as Python's repr does, which is how Python
// FastMCP quotes discriminator values in the text it writes.
func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == quote:
			b.WriteString(`\` + quote)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}

// flattenDiscriminatorDefinition returns a copy of schema with its
// discriminator's subtypes flattened in, or schema itself when it has
// oneOf or anyOf, which already reference the subtypes, or no mapping.
func flattenDiscriminatorDefinition(schema any, defs *object) any {
	o, ok := schema.(*object)
	if !ok || o.has("oneOf") || o.has("anyOf") {
		return schema
	}
	props := flattenDiscriminatorSubtypes(o, defs)
	if props == nil {
		return schema
	}
	out := o.without("discriminator")
	out.set("properties", props)
	return out
}

// flattenDiscriminatorDefinitions flattens the discriminated parents among
// defs. A subtype that composes its parent through allOf still means the
// parent's own fields plus its own, so those references are pointed at an
// unflattened copy of the parent, named with a Base suffix.
func flattenDiscriminatorDefinitions(defs *object) *object {
	flattened := newObject()
	for _, name := range defs.keyList() {
		flattened.set(name, flattenDiscriminatorDefinition(defs.get(name), defs))
	}
	baseRefs := map[string]string{}
	for _, name := range defs.keyList() {
		original, ok := defs.get(name).(*object)
		if !ok || flattened.get(name) == any(original) {
			continue
		}
		base := name + "Base"
		for defs.has(base) || flattened.has(base) {
			base += "_"
		}
		flattened.set(base, original.without("discriminator"))
		baseRefs[name] = defsPrefix + strings.ReplaceAll(strings.ReplaceAll(base, "~", "~0"), "/", "~1")
	}
	if len(baseRefs) == 0 {
		return flattened
	}
	for _, name := range flattened.keyList() {
		schema, ok := flattened.get(name).(*object)
		if !ok {
			continue
		}
		allOf, ok := schema.list("allOf")
		if !ok {
			continue
		}
		members := make([]any, len(allOf))
		for i, m := range allOf {
			members[i] = m
			o, ok := m.(*object)
			if !ok {
				continue
			}
			ref, _ := o.str("$ref")
			if base, ok := baseRefs[discriminatorTargetName(ref)]; ok && ref != "" {
				c := o.clone()
				c.set("$ref", base)
				members[i] = c
			}
		}
		c := schema.clone()
		c.set("allOf", members)
		flattened.set(name, c)
	}
	return flattened
}
