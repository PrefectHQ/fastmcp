package openapi_test

import (
	"context"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestGeneratedTemplateAvailableToCoreLookup(t *testing.T) {
	t.Parallel()
	for _, parameter := range []string{"id", "pet.id", "$top"} {
		t.Run(parameter, func(t *testing.T) {
			t.Parallel()
			doc := strings.NewReplacer("{id}", "{"+parameter+"}", `"name": "id"`, `"name": "`+parameter+`"`).Replace(petsDoc)
			s, err := openapi.New("pets", []byte(doc), openapi.WithServerURL(), openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
			if err != nil {
				t.Fatal(err)
			}
			fastmcp.AddTool(s, "lookup", func(ctx context.Context, _ struct{}) (string, error) {
				template, ok := fastmcp.LookupResourceTemplate(ctx, "resource://get_pet/7")
				if !ok {
					return "", nil
				}
				return template.Name, nil
			})
			name, failed := callText(t, fastmcptest.Connect(t, s), "lookup", nil)
			if failed || name != "get_pet" {
				t.Fatalf("core lookup returned %q, failed %t, want get_pet", name, failed)
			}
		})
	}
}

func TestDisabledDottedTemplateReadAnswersLikeUnknown(t *testing.T) {
	t.Parallel()
	doc := strings.NewReplacer("{id}", "{pet.id}", `"name": "id"`, `"name": "pet.id"`).Replace(petsDoc)
	s, err := openapi.New("pets", []byte(doc), openapi.WithServerURL(), openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	if err != nil {
		t.Fatal(err)
	}
	s.Disable(fastmcp.Match{Names: []string{"get_pet"}})
	uri := "resource://get_pet/7"
	_, got := fastmcptest.Connect(t, s).ReadResource(t.Context(), uri)
	_, want := fastmcptest.Connect(t, fastmcp.New("empty")).ReadResource(t.Context(), uri)
	if got == nil || want == nil || got.Error() != want.Error() {
		t.Fatalf("disabled read = %v, unknown read = %v", got, want)
	}
}
