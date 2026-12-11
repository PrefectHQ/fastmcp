package openapi

import (
	"slices"
	"strings"
)

// isJSONMediaType reports whether a media type, without its parameters,
// is application/json or a +json type.
func isJSONMediaType(contentType string) bool {
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// bodyIsFlattened reports whether a body schema is split into one tool
// argument per property: it names properties, and any reference it has
// merges into them without loss.
func bodyIsFlattened(schema, defs *object) bool {
	return schema.truthy("properties") && refIsMergeableObject(schema, defs)
}

// jsonBodyAcceptsExtraProperties reports whether arguments the route does
// not declare go into its JSON body as extra fields: the body is
// flattened and its own schema allows additionalProperties.
func (r *route) jsonBodyAcceptsExtraProperties() bool {
	ct, schema := r.body.contentType()
	if schema == nil || !isJSONMediaType(ct) || !bodyIsFlattened(schema, r.requestSchemas) {
		return false
	}
	switch schema.get("additionalProperties").(type) {
	case bool:
		return schema.get("additionalProperties") == true
	case *object:
		return true
	}
	return false
}

// combineSchemas builds a route's tool input schema from its parameters
// and request body, and the map from each argument to where it goes. It
// is Python FastMCP's _combine_schemas_and_map_params: a body object's
// properties become arguments of their own, any other body is one
// argument, and a parameter whose name another parameter or a body
// argument also uses gets its location as a suffix, as in id__path.
//
// Like Python's, it changes the route's stored body schema as it merges
// it, which is the schema later requests read.
func combineSchemas(r *route) (*object, []argument) {
	schema, args, err := combine(r)
	if err != nil {
		return objectOf("type", "object", "properties", newObject()), nil
	}
	return schema, args
}

func combine(r *route) (*object, []argument, error) {
	properties := newObject()
	var required []any
	var args []argument
	bodySchema := newObject()
	bodyProps := newObject()
	bodyDefs := newObject()
	_, stored := r.body.contentType()
	if stored != nil {
		bodySchema = stored
		if defs, ok := bodySchema.obj("$defs"); ok {
			bodyDefs = mapObjects(defs, replaceRefsWithDefs)
		}
		if r.body.description != "" && !bodySchema.truthy("description") {
			bodySchema.set("description", r.body.description)
		}
		_, hasAllOf := bodySchema.list("allOf")
		refIsObject := refIsMergeableObject(bodySchema, r.requestSchemas)
		_, propsAreObject := bodySchema.obj("properties")
		if hasAllOf || bodySchema.has("$ref") && propsAreObject && refIsObject {
			members, err := allOfMembers(bodySchema, r.requestSchemas)
			if err != nil {
				return nil, nil, err
			}
			merged := newObject()
			var mergedRequired []any
			for _, sub := range members {
				props, _ := sub.obj("properties")
				for _, name := range props.keyList() {
					prop := props.get(name)
					if !hasAllOf && merged.has(name) && !equal(merged.get(name), prop) {
						prop = objectOf("allOf", []any{merged.get(name), prop})
					}
					merged.set(name, prop)
				}
				if req, ok := sub.list("required"); ok {
					mergedRequired = append(mergedRequired, req...)
				}
				if d, ok := sub.obj("discriminator"); ok && !hasAllOf {
					bodySchema.set("discriminator", d)
				}
			}
			bodySchema.set("properties", merged)
			if len(mergedRequired) > 0 {
				bodySchema.set("required", dedupe(mergedRequired))
			}
			bodySchema.del("allOf")
			if refIsObject {
				bodySchema.del("$ref")
			}
		}
		if !refIsObject {
			ref := bodySchema.get("$ref")
			siblings := bodySchema.without("$ref")
			if !siblings.truthy("properties") {
				siblings.del("properties")
			}
			if siblings.len() > 0 {
				bodySchema = objectOf("allOf", []any{objectOf("$ref", ref), siblings})
			} else {
				bodySchema = objectOf("$ref", ref)
			}
		}
		if flattened := flattenDiscriminatorSubtypes(bodySchema, r.requestSchemas); flattened != nil {
			bodySchema.set("properties", flattened)
			bodySchema.del("discriminator")
		}
		if refIsObject {
			if props, ok := bodySchema.obj("properties"); ok {
				bodyProps = props
			}
		}
	}

	bodyArgNames := map[string]bool{}
	for _, name := range bodyProps.keyList() {
		bodyArgNames[name] = true
	}
	bodyArgName := "body"
	if stored != nil && bodyProps.len() == 0 {
		if !bodySchema.has("$ref") {
			bodyArgName = wholeBodyName(bodySchema)
		}
		bodyArgNames[bodyArgName] = true
	}
	counts := map[string]int{}
	for _, p := range r.params {
		counts[p.name]++
	}
	for _, p := range r.params {
		name := p.name
		ps := p.schema.clone()
		if p.description != "" && !ps.truthy("description") {
			ps.set("description", p.description)
		}
		if bodyArgNames[p.name] || counts[p.name] > 1 {
			name = p.name + "__" + p.in
			note := "(" + capitalize(p.in) + " parameter)"
			if desc, _ := ps.str("description"); desc != "" {
				note = desc + " " + note
			}
			ps.set("description", note)
		}
		if p.required {
			required = append(required, name)
		}
		args = append(args, argument{name: name, location: p.in, openAPIName: p.name})
		properties.set(name, ps)
	}
	if stored != nil {
		if bodyProps.len() > 0 {
			for _, name := range bodyProps.keyList() {
				properties.set(name, bodyProps.get(name))
				args = append(args, argument{name: name, location: "body", openAPIName: name})
			}
			if req, ok := bodySchema.list("required"); ok && r.body.required {
				required = append(required, req...)
			}
		} else {
			properties.set(bodyArgName, bodySchema)
			if r.body.required {
				required = append(required, bodyArgName)
			}
			args = append(args, argument{name: bodyArgName, location: "body", openAPIName: bodyArgName})
		}
	}
	if required == nil {
		required = []any{}
	}
	result := objectOf("type", "object", "properties", properties, "required", required)
	if bodyProps.len() > 0 && r.jsonBodyAcceptsExtraProperties() {
		result.set("additionalProperties", bodySchema.get("additionalProperties"))
	}
	all := r.requestSchemas.clone()
	for _, k := range bodyDefs.keyList() {
		all.set(k, bodyDefs.get(k))
	}
	if defs := flattenDiscriminatorDefinitions(all); defs.len() > 0 {
		result.set("$defs", defs)
	}
	bodyNames := map[string]bool{}
	for _, name := range bodyProps.keyList() {
		bodyNames[name] = true
	}
	return convertInputSchema(result, bodyNames, r.version), dedupeArgs(args), nil
}

// wholeBodyName is the argument name of a body that is not split into
// properties: its title in lower case with other characters as
// underscores, or body_data when that is empty or starts with a digit.
func wholeBodyName(schema *object) string {
	title := "body"
	if t, ok := schema.str("title"); ok {
		title = t
	}
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	name := b.String()
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return "body_data"
	}
	return name
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

// dedupe returns list without repeated values, keeping first positions.
func dedupe(list []any) []any {
	var out []any
	for _, v := range list {
		if !containsValue(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// dedupeArgs keeps the last mapping of each argument name in the position
// of its first, as assigning to a Python dict does.
func dedupeArgs(args []argument) []argument {
	var out []argument
	for _, a := range args {
		i := slices.IndexFunc(out, func(b argument) bool { return b.name == a.name })
		if i >= 0 {
			out[i] = a
		} else {
			out = append(out, a)
		}
	}
	return out
}

// convertInputSchema converts a combined input schema to JSON Schema, and
// removes readOnly properties, which the server sets and a request does
// not send. Only the body properties flattened into arguments can be
// removed at the top level; parameters and a whole-body argument stay.
func convertInputSchema(schema *object, bodyNames map[string]bool, version string) *object {
	properties, _ := schema.obj("properties")
	required, _ := schema.list("required")
	defs, _ := schema.obj("$defs")
	c := converter{version: version, removeReadOnly: true, defs: defs}

	bodyProps := newObject()
	for _, name := range properties.keyList() {
		if bodyNames[name] {
			bodyProps.set(name, properties.get(name))
		}
	}
	bodyRequired := []any{}
	for _, n := range required {
		if s, _ := n.(string); bodyNames[s] {
			bodyRequired = append(bodyRequired, n)
		}
	}
	body := c.convertObject(objectOf("properties", bodyProps, "required", bodyRequired))
	convertedBody, _ := body.obj("properties")
	keptRequired, _ := body.list("required")

	converted := newObject()
	for _, name := range properties.keyList() {
		switch {
		case !bodyNames[name]:
			converted.set(name, c.convert(properties.get(name)))
		case convertedBody.has(name):
			converted.set(name, convertedBody.get(name))
		}
	}
	outRequired := []any{}
	for _, n := range required {
		s, _ := n.(string)
		if !bodyNames[s] || containsValue(keptRequired, n) {
			outRequired = append(outRequired, n)
		}
	}
	result := objectOf("type", "object", "properties", converted, "required", outRequired)
	switch extra := schema.get("additionalProperties").(type) {
	case nil:
	case *object:
		result.set("additionalProperties", c.convertObject(extra))
	default:
		result.set("additionalProperties", extra)
	}
	if defs != nil {
		result.set("$defs", mapObjects(defs, c.convertObject))
	}
	return result
}
