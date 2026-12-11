package openapi

import (
	"testing"
)

func TestConvertedSchema(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, source, want string
		filter             bool
	}{
		{"boolean schema", "true", "true", false},
		{"integer exclusive flag", `{"minimum":2,"exclusiveMinimum":1}`, `{"exclusiveMinimum":2}`, false},
		{"explicitly not nullable", `{"nullable":false,"type":"string"}`, `{"type":"string"}`, false},
		{"list of types", `{"nullable":true,"type":["integer","number"]}`, `{"type":["integer","number","null"]}`, false},
		{"existing nullable branch", `{"nullable":true,"anyOf":[{"type":"null"}]}`, `{"anyOf":[{"type":"null"}]}`, false},
		{"add nullable branch", `{"nullable":true,"anyOf":[{"type":"string"}]}`, `{"anyOf":[{"type":"string"},{"type":"null"}]}`, false},
		{"nested item", `{"items":{"nullable":true,"type":"string"}}`, `{"items":{"type":["string","null"]}}`, false},
		{"tuple items", `{"items":[{"type":"string"}]}`, `{"items":[{"type":"string"}]}`, false},
		{"nullable member", `{"allOf":[{"type":"string","nullable":true}]}`, `{"allOf":[{"type":["string","null"]}]}`, false},
		{"unnamed discriminator", `{"discriminator":{}}`, `{}`, false},
		{"required discriminator", `{"discriminator":{"propertyName":"kind"},"oneOf":[{},{"required":["name"]},{"required":["kind"]},{"required":false}]}`, `{"anyOf":[{"required":["kind"]},{"required":["name","kind"]},{"required":["kind"]},{"required":false}]}`, false},
		{"read-only property in composition", `{"$defs":{"Flag":{"readOnly":true}},"properties":{"hidden":{"$ref":"#/$defs/Flag"},"shown":true},"allOf":[{"properties":{"hidden":{}},"required":["hidden"]}]}`, `{"$defs":{"Flag":{}},"properties":{"shown":true},"allOf":[{"properties":{}}]}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := converter{version: "3.0.3", removeReadOnly: tc.filter}
			got := c.convert(readValue(t, tc.source))
			if !equal(got, readValue(t, tc.want)) {
				b, _ := marshal(got)
				t.Errorf("schema = %s, want %s", b, tc.want)
			}
		})
	}
}

func TestDefinitionPointers(t *testing.T) {
	t.Parallel()
	defs := readObject(t, `{"Leaf":{"oneOf":[{"type":"string"}]}}`)
	for _, tc := range []struct {
		pointer string
		want    any
	}{
		{"Leaf/oneOf/0/type", "string"}, {"Leaf/oneOf/", nil}, {"Leaf/oneOf/-", nil}, {"Leaf/oneOf/1", nil}, {"Leaf/oneOf/0/type/x", nil},
	} {
		t.Run(tc.pointer, func(t *testing.T) {
			t.Parallel()
			if got := resolveDefinitionPointer(defs, tc.pointer); got != tc.want {
				t.Errorf("value = %v, want %v", got, tc.want)
			}
		})
	}
	for _, ref := range []string{"elsewhere.json", "#/paths/pets"} {
		if name := refComponentName(ref); name != "" {
			t.Errorf("name for %q = %q", ref, name)
		}
	}
}

func TestRewriteReferencesInsideSchemaMaps(t *testing.T) {
	t.Parallel()
	source := readObject(t, `{"properties":{"$ref":"#/components/schemas/P"},"dependentSchemas":{"p":{"$ref":"#/components/schemas/P"}},"patternProperties":{"x":true},"prefixItems":[false]}`)
	want := readObject(t, `{"properties":{"$ref":"#/$defs/P"},"dependentSchemas":{"p":{"$ref":"#/$defs/P"}},"patternProperties":{"x":true},"prefixItems":[false]}`)
	if got := replaceRefsWithDefs(source); !equal(got, want) {
		t.Errorf("rewritten schema = %v", got)
	}
}
