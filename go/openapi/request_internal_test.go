package openapi

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestAcceptsNull(t *testing.T) {
	t.Parallel()
	defs := readObject(t, `{"Text":{"type":"string"},"Loop":{"$ref":"#/$defs/Loop"}}`)
	for _, tc := range []struct {
		schema string
		want   bool
	}{
		{"true", true},
		{"false", false},
		{"null", true},
		{`{"type":["number","null"]}`, true},
		{`{"type":["number"]}`, false},
		{`{"enum":["x"]}`, false},
		{`{"const":"x"}`, false},
		{`{"$ref":"#/$defs/Text"}`, false},
		{`{"$ref":"#/$defs/Loop"}`, false},
		{`{"allOf":[false]}`, false},
		{`{"anyOf":[false]}`, false},
		{`{"oneOf":[false,true]}`, true},
		{`{"oneOf":[true,true]}`, false},
		{`{"not":{}}`, false},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			if got := acceptsNull(readValue(t, tc.schema), defs, 0); got != tc.want {
				t.Errorf("accepts null = %t, want %t", got, tc.want)
			}
		})
	}
}

func bodyRoute(media string, schema *object) *route {
	return &route{Route: Route{Method: "POST", Path: "/pets"}, body: &requestBody{content: objectOf(media, schema)}, requestSchemas: newObject()}
}

func TestBuildNullableBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, schema, input, args, want string
		names                           []string
	}{
		{"whole null", `{"type":["string","null"]}`, `{"properties":{"body":true}}`, `{"body":null}`, "null", []string{"body"}},
		{"nullable extra", `{"properties":{"n":{}},"additionalProperties":true}`, `{"properties":{"n":{}},"additionalProperties":true}`, `{"extra":null}`, `{"extra":null}`, nil},
		{"refused extra", `{"properties":{"n":{}},"additionalProperties":true}`, `{"properties":{"n":{}}}`, `{"extra":null}`, "", nil},
		{"multiple properties", `{}`, `{"properties":{"a":{},"b":{}}}`, `{"a":1,"b":2}`, `{"a":1,"b":2}`, []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := bodyRoute("application/json", readObject(t, tc.schema))
			r.inputSchema = readObject(t, tc.input)
			for _, n := range tc.names {
				r.arguments = append(r.arguments, argument{name: n, openAPIName: n, location: "body"})
			}
			req, err := build(r, "http://pets.test", readObject(t, tc.args))
			if err != nil || string(req.body) != tc.want {
				t.Fatalf("request = %v, error = %v, want %s", req, err, tc.want)
			}
		})
	}
}

func TestURLEncodedProperties(t *testing.T) {
	t.Parallel()
	r := bodyRoute("application/x-www-form-urlencoded", readObject(t, `{"$defs":{"Loop":{"$ref":"#/$defs/Loop"},"Item":{"type":["object","null"]}},"allOf":[{"properties":{"data":{"type":"array","items":[{"$ref":"#/$defs/Item"}]},"n":{"type":"array"},"absent":{"$ref":"#/$defs/Loop"}}},{"$ref":"#/$defs/Loop"},{"additionalProperties":{"anyOf":[{"type":"object"}]}}]}`))
	var req builtRequest
	err := req.setBody(r, readObject(t, `{"data":[{}],"extra":{},"n":["x"],"absent":null}`))
	if err != nil || string(req.body) != "data=%5B%7B%7D%5D&extra=%7B%7D&n=x&absent=" {
		t.Fatalf("body = %s, error = %v", req.body, err)
	}
	if schemaIsArrayOfObjects(nil, nil, nil, nil) {
		t.Fatal("absent schema describes an array")
	}
}

func TestBuildPathAndQuery(t *testing.T) {
	t.Parallel()
	r := &route{Route: Route{Path: "/{id}/{id}"}}
	if _, err := buildURL(r, "http://pets.test", newObject()); !errors.Is(err, errMissingPathParams) || !strings.HasSuffix(err.Error(), "{'id'}") {
		t.Fatalf("missing path error = %v", err)
	}
	u, err := buildURL(r, "http://pets.test", objectOf("unused", "ignored", "id", "p"))
	if err != nil || u != "http://pets.test/p/p" {
		t.Fatalf("URL = %s, error = %v", u, err)
	}
	got := serializeQuery(r, objectOf("extra", []any{"a", nil}))
	if !reflect.DeepEqual(got, []queryPair{{"extra", "a"}, {"extra", "null"}}) {
		t.Fatalf("query = %v", got)
	}
}

func TestUnencodableRequestBody(t *testing.T) {
	t.Parallel()
	req := builtRequest{}
	if err := req.setBody(bodyRoute("application/json", newObject()), objectOf("x", func() {})); err == nil {
		t.Fatal("sent unsupported JSON")
	}
	if allStrings([]any{"a", nil}) {
		t.Fatal("null accepted as a multipart string")
	}
}

func TestQueryRepresentsOverflowingNumber(t *testing.T) {
	t.Parallel()
	value := readObject(t, `{"amount":1e999}`)
	got := serializeQuery(&route{}, value)
	if !reflect.DeepEqual(got, []queryPair{{"amount", "1e999"}}) {
		t.Errorf("query = %v", got)
	}
}

func TestRawBodyUsesItsDeclaredCharset(t *testing.T) {
	t.Parallel()
	r := bodyRoute("text/plain; charset=windows-1252", objectOf("type", "string"))
	var req builtRequest
	if err := req.setBody(r, "€"); err != nil {
		t.Fatal(err)
	}
	if got := string(req.body); got != "\x80" {
		t.Errorf("body = %x, want 80", got)
	}
}

func TestUnrecognizedRequestCharset(t *testing.T) {
	t.Parallel()
	if _, err := encodeText("hello", "text/plain; charset=unknown"); err == nil {
		t.Fatal("accepted an unknown request charset")
	}
}

func TestLatin1RequestCharsetAlias(t *testing.T) {
	t.Parallel()
	body, err := encodeText("résumé", "text/plain; charset=latin-1")
	if err != nil || string(body) != "r\xe9sum\xe9" {
		t.Fatalf("body %x, error %v", body, err)
	}
}
