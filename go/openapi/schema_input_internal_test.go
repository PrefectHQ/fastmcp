package openapi

import "testing"

func TestReferencedInputBodies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body, defs, properties string
	}{
		{
			"merged property constraints",
			`{"$ref":"#/$defs/Item","properties":{"score":{"minimum":0}}}`,
			`{"Item":{"type":"object","properties":{"score":{"type":"integer"}},"discriminator":{"propertyName":"kind"}}}`,
			`{"score":{"allOf":[{"type":"integer"},{"minimum":0}]}}`,
		},
		{"retained scalar reference", `{"$ref":"#/$defs/Scalar","properties":{}}`, `{"Scalar":{"type":"string"}}`, `{"body":{"$ref":"#/$defs/Scalar"}}`},
		{"retained ref sibling", `{"$ref":"#/$defs/Scalar","description":"label"}`, `{"Scalar":{"type":"string"}}`, `{"body":{"allOf":[{"$ref":"#/$defs/Scalar"},{"description":"label"}]}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := bodyRoute("application/json", readObject(t, tc.body))
			r.requestSchemas = readObject(t, tc.defs)
			schema, args := combineSchemas(r)
			props, _ := schema.obj("properties")
			if len(args) != 1 || !equal(props, readObject(t, tc.properties)) {
				actual, _ := marshal(props)
				t.Fatalf("properties = %s, arguments = %v", actual, args)
			}
		})
	}
}

func TestInputBodyWithInlineDefinitions(t *testing.T) {
	t.Parallel()
	r := bodyRoute("application/json", readObject(t, `{"title":"9pet","type":"array","$defs":{"Pet":{"type":"string"}},"items":{"$ref":"#/$defs/Pet"}}`))
	schema, args := combineSchemas(r)
	defs, _ := schema.obj("$defs")
	if len(args) != 1 || args[0].name != "body_data" || !equal(defs, readObject(t, `{"Pet":{"type":"string"}}`)) {
		t.Fatalf("schema = %v, arguments = %v", schema, args)
	}
}

func TestCollidingArgumentKeepsLastMapping(t *testing.T) {
	t.Parallel()
	r := &route{params: []parameter{{name: "id", in: "", schema: newObject()}, {name: "id", in: "", schema: objectOf("type", "string")}}, requestSchemas: newObject()}
	schema, args := combineSchemas(r)
	props, _ := schema.obj("properties")
	if len(args) != 1 || args[0].name != "id__" || !equal(props.get("id__"), readObject(t, `{"type":"string","description":"( parameter)"}`)) {
		t.Fatalf("properties = %v, arguments = %v", props, args)
	}
}

func TestResponseWithInlineAndDocumentDefinitions(t *testing.T) {
	t.Parallel()
	r := route{version: "3.1.0", responseSchemas: readObject(t, `{"Pet":{"type":"object","properties":{"kind":{"$ref":"#/$defs/Kind"}},"$defs":{"Kind":{"type":"string"}}}}`)}
	r.responses = []response{{code: "200", content: objectOf("application/json", objectOf("$ref", "#/$defs/Pet"))}}
	out := r.outputSchema()
	defs, _ := out.obj("$defs")
	if !defs.has("Pet") || !equal(defs.get("Kind"), objectOf("type", "string")) {
		t.Fatalf("output definitions = %v", defs)
	}
}

func TestPermissiveWrappedSchema(t *testing.T) {
	t.Parallel()
	s := permissiveOutputSchema(objectOf(wrapKey, true))
	want := readObject(t, `{"type":"object","additionalProperties":true,"x-fastmcp-wrap-result":true,"properties":{"result":{}}}`)
	if !equal(s, want) {
		t.Errorf("schema = %v", s)
	}
}

func TestBooleanResponseSchemaHasNoComponentName(t *testing.T) {
	t.Parallel()
	if got := topLevelSchemaName(true); got != "" {
		t.Errorf("name = %q", got)
	}
}
