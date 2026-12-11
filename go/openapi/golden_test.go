package openapi_test

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/middleware"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

// goldenConfigs are the configurations testdata/golden.py lists each
// document's components under, as options.
var goldenConfigs = map[string][]openapi.Option{
	"default": nil,
	"components": {
		openapi.WithRouteMaps(
			openapi.RouteMap{Methods: []string{"DELETE"}, Type: openapi.Exclude},
			openapi.RouteMap{Methods: []string{"GET"}, Pattern: regexp.MustCompile(`\{`), Type: openapi.ResourceTemplate, ComponentTags: []string{"templated"}},
			openapi.RouteMap{Methods: []string{"GET"}, Type: openapi.Resource},
		),
		openapi.WithTags("api"),
	},
}

// listed returns what a client lists from a server that serves doc with
// opts, as JSON values.
func listed(t *testing.T, doc []byte, opts ...openapi.Option) map[string]any {
	t.Helper()
	// Python adds DereferenceRefsMiddleware to every server by default.
	defaults := []openapi.Option{
		openapi.WithBaseURL("http://api.test"),
		openapi.WithServerOptions(fastmcp.WithMiddleware(middleware.NewDereferenceRefsMiddleware())),
	}
	s, err := openapi.New("golden", doc, append(defaults, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	c := fastmcptest.Connect(t, s)
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	resources, err := c.ListResources(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	templates, err := c.ListResourceTemplates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return jsonValue(t, map[string]any{"tools": tools, "resources": resources, "resourceTemplates": templates})
}

func jsonValue(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// normalized removes what differs between the two implementations for
// reasons outside this package, from one configuration's lists:
//
//   - Python gives every tool a title made from its name, and fastmcp-go
//     gives a tool no title it was not given;
//   - Python sends _meta.fastmcp.tags even when it is empty, and
//     fastmcp-go leaves out an empty _meta;
//   - fastmcp-go lists components sorted by name or URI, and Python in
//     the order it built them.
func normalized(lists map[string]any) map[string]any {
	for kind, key := range map[string]string{"tools": "name", "resources": "uri", "resourceTemplates": "uriTemplate"} {
		items, _ := lists[kind].([]any)
		for _, item := range items {
			fields, _ := item.(map[string]any)
			if kind == "tools" {
				delete(fields, "title")
			}
			meta, _ := fields["_meta"].(map[string]any)
			ns, _ := meta["fastmcp"].(map[string]any)
			if tags, _ := ns["tags"].([]any); len(tags) == 0 {
				delete(ns, "tags")
			}
			if len(ns) == 0 {
				delete(meta, "fastmcp")
			}
			if len(meta) == 0 {
				delete(fields, "_meta")
			}
		}
		slices.SortFunc(items, func(x, y any) int {
			a, _ := x.(map[string]any)[key].(string)
			b, _ := y.(map[string]any)[key].(string)
			return cmp.Compare(a, b)
		})
		if items == nil {
			items = []any{}
		}
		lists[kind] = items
	}
	return lists
}

// TestComponentsMatchPython lists each test document's components and
// compares them with what Python FastMCP lists for the same document,
// which testdata/golden.py recorded.
func TestComponentsMatchPython(t *testing.T) {
	t.Parallel()
	docs, err := filepath.Glob("testdata/docs/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range docs {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := readFile(t, filepath.ToSlash(path))
			raw := readFile(t, "testdata/golden/"+name+".json")
			var golden map[string]map[string]any
			if err := json.Unmarshal(raw, &golden); err != nil {
				t.Fatal(err)
			}
			for config, opts := range goldenConfigs {
				got, want := normalized(listed(t, doc, opts...)), normalized(golden[config])
				if !reflect.DeepEqual(got, want) {
					g, _ := json.MarshalIndent(got, "", " ")
					w, _ := json.MarshalIndent(want, "", " ")
					if dir := os.Getenv("GOLDEN_DUMP"); dir != "" {
						out, err := os.OpenRoot(dir)
						if err != nil {
							t.Fatal(err)
						}
						_ = out.WriteFile(name+"."+config+".go.json", g, 0o600)
						_ = out.WriteFile(name+"."+config+".py.json", w, 0o600)
						_ = out.Close()
					}
					t.Errorf("%s: Go lists\n%s\nPython lists\n%s", config, g, w)
				}
			}
		})
	}
}
