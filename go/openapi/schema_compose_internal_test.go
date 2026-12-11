package openapi

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCompositionRetainsRefSiblingsAndResolvesDiamonds(t *testing.T) {
	t.Parallel()
	base := objectOf("title", "base")
	left := readObject(t, `{"allOf":[{"$ref":"#/$defs/Base"}],"title":"left"}`)
	defs := objectOf("Base", base, "Left", left)
	root := readObject(t, `{"allOf":[{"$ref":"#/$defs/Left","title":"sibling"},{"$ref":"#/$defs/Base"},{"$ref":"#/$defs/Left"}]}`)
	members, err := allOfMembers(root, defs)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, m := range members {
		title, _ := m.str("title")
		titles = append(titles, title)
	}
	if want := []string{"sibling", "base", "left"}; !slices.Equal(titles, want) {
		t.Errorf("members = %v, want %v", titles, want)
	}
}

func TestRecursiveComposition(t *testing.T) {
	t.Parallel()
	node := newObject()
	node.set("allOf", []any{node})
	members, err := allOfMembers(node, nil)
	if err != nil || len(members) != 1 || members[0] != node {
		t.Fatalf("inline cycle returned %d members, error %v", len(members), err)
	}
	ref := objectOf("$ref", "#/$defs/S")
	members, err = allOfMembers(ref, objectOf("S", ref))
	if err != nil || len(members) != 1 || members[0] != ref {
		t.Fatalf("reference cycle returned %d members, error %v", len(members), err)
	}
}

func TestCompositionWorkBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		visits, merged, retained int
		node                     string
	}{
		{"read count", maxCompositionMembers, 0, 0, "{}"},
		{"child read count", maxCompositionMembers - 1, 0, 0, `{"allOf":[{}]}`},
		{"child merge count", 0, maxCompositionMembers - 1, 0, `{"allOf":[{}]}`},
		{"trailing merge count", 0, maxCompositionMembers, 0, "{}"},
		{"retained count", 0, 0, maxCompositionMembers, "{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := memberCollector{cached: map[*object]cachedMembers{}, active: map[string]bool{}, visits: tc.visits, merged: tc.merged, retained: tc.retained}
			if _, _, _, err := c.collect(readObject(t, tc.node), nil); !errors.Is(err, errTooManyMembers) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestCachedMembersWithActiveDependencies(t *testing.T) {
	t.Parallel()
	ref := objectOf("$ref", "#/$defs/S")
	c := memberCollector{defs: objectOf("S", objectOf("type", "object")), cached: map[*object]cachedMembers{}, active: map[string]bool{}}
	if _, _, _, err := c.collect(ref, []string{"another"}); err != nil {
		t.Fatal(err)
	}
	got, _, cut, err := c.collect(ref, []string{"S"})
	if err != nil || !cut || len(got) != 1 || got[0] != ref {
		t.Fatalf("cycle returned %d members, cut %v, error %v", len(got), cut, err)
	}
}

func TestMergeableRefs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema string
		want   bool
	}{
		{`{"type":"string"}`, false},
		{`{"additionalProperties":true}`, false},
		{`{"properties":{}}`, true},
		{`{"oneOf":[]}`, false},
		{`{"oneOf":[],"discriminator":{"propertyName":"kind","mapping":{}}}`, true},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			got := refIsMergeableObject(objectOf("$ref", "#/$defs/S"), objectOf("S", readObject(t, tc.schema)))
			if got != tc.want {
				t.Errorf("mergeable = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestCompositionLimitKeepsSchemaFallbacks(t *testing.T) {
	t.Parallel()
	members := make([]any, maxCompositionMembers+1)
	member := newObject()
	for i := range members {
		members[i] = member
	}
	large := objectOf("allOf", members)
	defs := objectOf("Large", large)
	if refIsMergeableObject(objectOf("$ref", "#/$defs/Large"), defs) {
		t.Error("merged an oversized definition")
	}
	r := bodyRoute("application/json", large)
	got, args := combineSchemas(r)
	if !equal(got, readObject(t, `{"type":"object","properties":{}}`)) || len(args) != 0 {
		t.Fatal("oversized body produced arguments")
	}
	d := readObject(t, `{"discriminator":{"propertyName":"kind","mapping":{"large":"Large"}}}`)
	if props := flattenDiscriminatorSubtypes(d, defs); props != nil {
		t.Fatal("flattened oversized discriminator")
	}
}

func TestDiscriminatorBaseNamesAndValues(t *testing.T) {
	t.Parallel()
	defs := readObject(t, `{"Animal":{"discriminator":{"propertyName":"kind","mapping":{"dog":"Dog","unknown":"#/elsewhere","invalid":true}}},"AnimalBase":{},"Flag":true,"Dog":{"allOf":[{"$ref":"#/$defs/Animal"},false],"properties":{"name":{"type":"string"}}}}`)
	out := flattenDiscriminatorDefinitions(defs)
	if !out.has("AnimalBase_") {
		t.Fatal("no unflattened base")
	}
	dog, _ := out.obj("Dog")
	members, _ := dog.list("allOf")
	if !equal(members, readValue(t, `[{"$ref":"#/$defs/AnimalBase_"},false]`)) {
		t.Errorf("subtype members = %v", members)
	}
	parent, _ := out.obj("Animal")
	props, _ := parent.obj("properties")
	kind, _ := props.obj("kind")
	description, _ := kind.str("description")
	if !strings.Contains(description, "'dog' uses name") {
		t.Errorf("kind description = %q", description)
	}
	for _, schema := range []string{
		`{"discriminator":{}}`, `{"discriminator":{"propertyName":"kind"}}`, `{"discriminator":{"propertyName":"kind","mapping":{"unknown":"Missing"}}}`,
	} {
		if got := flattenDiscriminatorSubtypes(readObject(t, schema), defs); got != nil {
			t.Errorf("flattened %s", schema)
		}
	}
	parent = readObject(t, `{"properties":{"kind":{"description":"Pet."}},"discriminator":{"propertyName":"kind","mapping":{"dog":"Dog"}}}`)
	props = flattenDiscriminatorSubtypes(parent, defs)
	kind, _ = props.obj("kind")
	description, _ = kind.str("description")
	if !strings.HasPrefix(description, "Pet. Selects") {
		t.Errorf("description = %q", description)
	}
}

func TestDiscriminatorValueQuoting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ value, want string }{
		{"can't", `"can't"`}, {"'\u0022", `'\'"'`}, {"a\\b\n\r\t\x01", `'a\\b\n\r\t\x01'`},
	} {
		if got := pyRepr(tc.value); got != tc.want {
			t.Errorf("quoted %q = %q, want %q", tc.value, got, tc.want)
		}
	}
}
