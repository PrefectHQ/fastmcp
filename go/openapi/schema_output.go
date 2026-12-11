package openapi

import "strings"

// successCodes are the response codes a tool's output comes from, in the
// order Python FastMCP prefers them.
var successCodes = []string{"200", "201", "202", "204"}

// jsonMediaTypes are the media types an output schema is read from, in
// the order Python FastMCP prefers them.
var jsonMediaTypes = []string{"application/json", "application/vnd.api+json", "application/hal+json", "application/ld+json", "text/json"}

// successResponse returns the response a tool's output comes from: the
// first of successCodes, or else the first 2xx code.
func successResponse(responses []response) (response, bool) {
	for _, code := range successCodes {
		for _, r := range responses {
			if r.code == code {
				return r, true
			}
		}
	}
	for _, r := range responses {
		if strings.HasPrefix(r.code, "2") {
			return r, true
		}
	}
	return response{}, false
}

// wrapKey marks an output schema whose result the tool wraps in an object
// under "result", because MCP requires structured content to be an object.
const wrapKey = "x-fastmcp-wrap-result"

// outputSchema returns a route's tool output schema, or nil when it has
// none: when the operation may answer without a body, or declares no
// schema for its success response. It is Python FastMCP's
// extract_output_schema_from_responses.
func (r *route) outputSchema() *object {
	for _, resp := range r.responses {
		if strings.HasPrefix(resp.code, "2") && resp.content.len() == 0 {
			return nil
		}
	}
	resp, ok := successResponse(r.responses)
	if !ok {
		return nil
	}
	var schema *object
	for _, ct := range jsonMediaTypes {
		if s, ok := resp.content.get(ct).(*object); ok {
			schema = s
			break
		}
	}
	if schema == nil {
		schema, _ = resp.content.get(resp.content.keys[0]).(*object)
	}
	if schema.len() == 0 {
		return nil
	}
	defs := r.responseSchemas
	out := replaceRefsWithDefs(schema)
	if ref, ok := out.str("$ref"); ok && defs.len() > 0 {
		if name, ok := strings.CutPrefix(ref, defsPrefix); ok {
			if def, ok := defs.get(name).(*object); ok {
				out = replaceRefsWithDefs(def)
			}
		}
	}
	definitions := mapObjects(defs, replaceRefsWithDefs)
	c := converter{version: r.version, removeWriteOnly: true, defs: definitions}
	out = c.convertObject(out)
	inline := newObject()
	if own, ok := out.obj("$defs"); ok {
		inline = mapObjects(own, replaceRefsWithDefs)
	}
	if out.get("type") != "object" {
		out = objectOf(
			"type", "object",
			"properties", objectOf("result", out),
			"required", []any{"result"},
			wrapKey, true,
		)
	}
	processed := newObject()
	if defs.len() > 0 {
		for _, name := range definitions.keyList() {
			processed.set(name, c.convert(definitions.get(name)))
		}
	}
	if processed.len() > 0 || inline.len() > 0 {
		all := processed.clone()
		for _, k := range inline.keyList() {
			all.set(k, inline.get(k))
		}
		out.set("$defs", all)
	}
	return out
}

// permissiveOutputSchema returns the schema a tool advertises when output
// validation is off: any object, keeping the wrap of a non-object result,
// whose result property a client reads.
func permissiveOutputSchema(schema *object) *object {
	out := objectOf("type", "object", "additionalProperties", true)
	if truthy(schema.get(wrapKey)) {
		out.set(wrapKey, true)
		out.set("properties", objectOf("result", newObject()))
	}
	return out
}
