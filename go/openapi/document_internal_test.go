package openapi

import (
	"errors"
	"strings"
	"testing"
)

func readValue(t *testing.T, raw string) any {
	t.Helper()
	v, err := decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func readObject(t *testing.T, raw string) *object {
	t.Helper()
	v, ok := readValue(t, raw).(*object)
	if !ok {
		t.Fatalf("expected an object in %s", raw)
	}
	return v
}

func TestDocumentLimits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"byte limit", make([]byte, maxDocumentSize+1), "larger than"},
		{"non-object", []byte("null"), "not a JSON object"},
		{"non-schema path", []byte(`{"openapi":"3.0.0","info":{"title":"API","version":"1"},"paths":[]}`), "invalid OpenAPI document"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseDocument(tc.data)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %s", err, tc.want)
			}
		})
	}
}

func TestRouteReferenceErrors(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, operation string }{
		{"parameter", `{"parameters":[{"$ref":"#/missing"}]}`},
		{"parameter schema", `{"parameters":[{"name":"limit","in":"query","schema":{"$ref":"#/missing"}}]}`},
		{"request body", `{"requestBody":{"$ref":"#/missing"}}`},
		{"request schema", `{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/missing"}}}}}`},
		{"response", `{"responses":{"200":{"$ref":"#/missing"}}}`},
		{"response schema", `{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/missing"}}}}}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := document{root: objectOf("paths", objectOf("/pets", objectOf("get", readObject(t, tc.operation))))}
			_, err := d.routes()
			if err == nil || !strings.Contains(err.Error(), "#/missing") {
				t.Fatalf("error = %v, want missing reference", err)
			}
		})
	}
}

func TestReferenceTargets(t *testing.T) {
	t.Parallel()
	d := document{root: readObject(t, `{"escaped/name":{"~":{"n":4}},"loop":{"$ref":"#/loop"}}`)}
	got, ok := d.pointer("#/escaped~1name/~0/n")
	if !ok || !equal(got, readValue(t, "4")) {
		t.Fatalf("resolved %v, %v", got, ok)
	}
	for _, ref := range []string{"other.json", "#/escaped~1name/~0/n/key", "#/empty"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			if _, ok := d.pointer(ref); ok {
				t.Fatalf("resolved %q", ref)
			}
		})
	}
	_, err := d.resolve(d.root.get("loop"), false)
	if err == nil || !strings.Contains(err.Error(), "chain") {
		t.Fatalf("cycle error = %v", err)
	}
	_, err = d.resolve(objectOf("$ref", "elsewhere.json"), false)
	if !errors.Is(err, errExternalRef) {
		t.Fatalf("external ref error = %v", err)
	}
}

func TestRouteParsingPreservesExtensionsAndOverrides(t *testing.T) {
	t.Parallel()
	d := document{version: "3.1.0", root: readObject(t, `{
		"components":{},"paths":{"ignored":false,"/pets":{
			"parameters":[{"name":"q","in":"query","description":"path"}],
			"get":{"x-options":{"flags":[true,1]},"parameters":[null,{"name":"q","in":"query","description":"operation","schema":true}],
				"requestBody":{"content":{"ignored":false}},"responses":{"299":{},"201":{},"203":{"$ref":"#/missing"}}},
			"post":{"requestBody":false,"responses":{"404":{}}}
		}}
	}`)}
	routes, err := d.routes()
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 2 || len(routes[0].params) != 1 || routes[0].params[0].description != "operation" {
		t.Fatalf("routes = %#v", routes)
	}
	flags := routes[0].Extensions["x-options"]
	got, _ := marshal(flags)
	if string(got) != `{"flags":[true,1]}` {
		t.Fatalf("extension = %s", got)
	}
	if got := routes[0].responses; len(got) != 2 || got[1].code != "299" {
		t.Fatalf("success responses = %v", got)
	}
	if routes[1].body != nil || len(routes[1].responses) != 0 {
		t.Fatalf("POST body = %v, success responses = %v", routes[1].body, routes[1].responses)
	}
}

func TestBrokenComponentSchema(t *testing.T) {
	t.Parallel()
	d := document{root: readObject(t, `{"components":{"schemas":{"S":{"$ref":"#/missing"}}}}`)}
	_, err := d.routes()
	if err == nil || !strings.Contains(err.Error(), "#/missing") {
		t.Fatalf("error = %v", err)
	}
}

func TestDocumentPointerIntoArray(t *testing.T) {
	t.Parallel()
	d := document{root: readObject(t, `{"schema":{"anyOf":[{"type":"string"},null]}}`)}
	for _, tc := range []struct {
		ref   string
		want  any
		found bool
	}{
		{"#/schema/anyOf/0/type", "string", true}, {"#/schema/anyOf/1", nil, true}, {"#/schema/anyOf/2", nil, false}, {"#/schema/anyOf/invalid", nil, false},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			t.Parallel()
			v, ok := d.pointer(tc.ref)
			if v != tc.want || ok != tc.found {
				t.Errorf("resolved (%v,%t), want (%v,%t)", v, ok, tc.want, tc.found)
			}
		})
	}
}

func TestInlineDefinitionExpansionBudget(t *testing.T) {
	t.Parallel()
	const spec = `{"openapi":"3.1.0","info":{"title":"test","version":"1"},"components":{
		"schemas":{"Pet":{"$defs":{"Label":{"type":"string"}},"anyOf":[{"$ref":"#/$defs/Label"}]}}
	}}`
	if err := loadDocument([]byte(spec), readObject(t, spec), 1); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("error = %v", err)
	}
}
