package openapi_test

import (
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"

	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestDocumentNeedsInfo(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"openapi":"3.0.3","paths":{}}`)
	if _, err := openapi.NewProvider(doc, openapi.WithBaseURL("https://api.test")); err == nil {
		t.Fatal("accepted an OpenAPI document without info")
	}
}

func TestProviderResolvesInlineBodyDefinitions(t *testing.T) {
	t.Parallel()
	doc := []byte(`{
		"openapi":"3.1.0", "info":{"title":"pets","version":"1"},
		"paths":{"/pets":{"post":{"operationId":"add_pets",
			"requestBody":{"content":{"application/json":{"schema":{
				"type":"array","items":{"$ref":"#/$defs/Pet"},"$defs":{"Pet":{"type":"string"}}
			}}}}, "responses":{"200":{"description":"OK"}}
		}}}
	}`)
	if _, err := openapi.NewProvider(doc, openapi.WithBaseURL("https://api.test")); err != nil {
		t.Fatal(err)
	}
}

func TestClientValidatesInlineDefinition(t *testing.T) {
	t.Parallel()
	doc := readFile(t, "testdata/docs/inline-definitions.json")
	p, err := openapi.New("Pets", doc, openapi.WithBaseURL("http://pets.test"))
	if err != nil {
		t.Fatal(err)
	}
	c := fastmcptest.Connect(t, p)
	text, failed := callText(t, c, "createItem", map[string]any{"item": map[string]any{"name": "Milo"}, "extra": 27})
	if !failed || !strings.Contains(text, "string") {
		t.Fatalf("result = %q, failed %t", text, failed)
	}
}

func TestOpenAPI30RequiresPathsAndOperationResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, document string }{
		{"missing paths", `{"openapi":"3.0.3","info":{"title":"Pets","version":"1"}}`},
		{"invalid path item", `{"openapi":"3.0.3","info":{"title":"Pets","version":"1"},"paths":{"/pets":false}}`},
		{"missing responses", `{"openapi":"3.0.3","info":{"title":"Pets","version":"1"},"paths":{"/pets":{"get":{}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := openapi.NewProvider([]byte(tc.document), openapi.WithBaseURL("https://pets.test")); err == nil {
				t.Fatal("accepted a document", tc.name)
			}
		})
	}
}
