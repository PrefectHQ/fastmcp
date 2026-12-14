package fastmcp_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

var testIcon = mcp.Icon{Source: "https://example.com/icon.png", MIMEType: "image/png", Sizes: []string{"48x48"}, Theme: "dark"}

func TestServerIdentityIsInTheDiscoverResult(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("orders",
		fastmcp.WithTitle("Order desk"),
		fastmcp.WithDescription("Looks up orders."),
		fastmcp.WithWebsiteURL("https://example.com"),
		fastmcp.WithIcons(testIcon))

	info := connect(t, s).InitializeResult().ServerInfo

	want := `{"name":"orders","title":"Order desk","description":"Looks up orders.","version":"` + fastmcp.Version() +
		`","websiteUrl":"https://example.com","icons":[{"src":"https://example.com/icon.png","mimeType":"image/png","sizes":["48x48"],"theme":"dark"}]}`
	if got := wireJSON(t, info); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// listing returns what each list method sends for one component, as JSON.
type listing func(*testing.T, *mcp.ClientSession) string

func listedTools(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return wireJSON(t, res.Tools[0])
}

func listedResources(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	res, err := cs.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return wireJSON(t, res.Resources[0])
}

func listedTemplates(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	res, err := cs.ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return wireJSON(t, res.ResourceTemplates[0])
}

func listedPrompts(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	res, err := cs.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return wireJSON(t, res.Prompts[0])
}

type noParams struct{}

func serverWith(register func(*fastmcp.Server)) *fastmcp.Server {
	s := fastmcp.New("meta")
	register(s)
	return s
}

func TestComponentMetadataIsInTheLists(t *testing.T) {
	t.Parallel()
	icons := fastmcp.Icons(testIcon)
	iconJSON := `"icons":[{"src":"https://example.com/icon.png","mimeType":"image/png","sizes":["48x48"],"theme":"dark"}]`
	annotated := fastmcp.ResourceAnnotations(mcp.Annotations{Audience: []mcp.Role{"user"}, Priority: 0.5, LastModified: "2026-01-02T03:04:05Z"})
	annotationJSON := `"annotations":{"audience":["user"],"lastModified":"2026-01-02T03:04:05Z","priority":0.5}`
	tests := []struct {
		name string
		list listing
		add  func(*fastmcp.Server)
		want string
	}{
		{"tool icons", listedTools, func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", says[noParams]("x"), icons)
		}, `"icons":[{"src"`},
		{"tool annotation title", listedTools, func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.ToolAnnotations(mcp.ToolAnnotations{Title: "Fancy"}))
		}, `"annotations":{"idempotentHint":false,"readOnlyHint":false,"title":"Fancy"}`},
		{"tool output schema", listedTools, func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.OutputSchema(&jsonschema.Schema{Type: "string"}))
		}, `"outputSchema":{"properties":{"result":{"type":"string"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true}`},
		{"resource icons", listedResources, func(s *fastmcp.Server) {
			fastmcp.AddResource(s, "file:///r", says0("x"), icons)
		}, iconJSON},
		{"resource annotations", listedResources, func(s *fastmcp.Server) {
			fastmcp.AddResource(s, "file:///r", says0("x"), annotated)
		}, annotationJSON},
		{"resource size", listedResources, func(s *fastmcp.Server) {
			fastmcp.AddResource(s, "file:///r", says0("x"), fastmcp.Size(1234))
		}, `"size":1234`},
		{"template icons", listedTemplates, func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "file:///r/{name}", says[nameParams]("x"), icons)
		}, iconJSON},
		{"template annotations", listedTemplates, func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "file:///r/{name}", says[nameParams]("x"), annotated)
		}, annotationJSON},
		{"prompt icons", listedPrompts, func(s *fastmcp.Server) {
			fastmcp.AddPrompt(s, "p", says[noParams]("x"), icons)
		}, iconJSON},
		{"prompt meta", listedPrompts, func(s *fastmcp.Server) {
			fastmcp.AddPrompt(s, "p", says[noParams]("x"), fastmcp.Meta(map[string]any{"team": "billing"}))
		}, `"_meta":{"fastmcp":{"tags":[]},"team":"billing"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.list(t, connect(t, serverWith(tt.add)))
			if !strings.Contains(got, tt.want) {
				t.Fatalf("%s\ndoes not contain %s", got, tt.want)
			}
		})
	}
}

type nameParams struct {
	Name string `json:"name"`
}

func says0(text string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return text, nil }
}

func TestIconsReplaceEarlierIcons(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("meta")
	other := mcp.Icon{Source: "data:image/png;base64,AA=="}
	fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.Icons(testIcon), fastmcp.Icons(other))

	got := listedTool(t, connect(t, s), "t").Icons

	if len(got) != 1 || got[0].Source != other.Source {
		t.Fatalf("icons %v", got)
	}
}

func TestResourceAnnotationsAreCopiedPerRegistration(t *testing.T) {
	t.Parallel()
	option := fastmcp.ResourceAnnotations(mcp.Annotations{Audience: []mcp.Role{"user"}})
	s := fastmcp.New("meta")
	fastmcp.AddResource(s, "file:///a", says0("a"), option)
	fastmcp.AddResource(s, "file:///b", says0("b"), option)

	res, err := connect(t, s).ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if res.Resources[0].Annotations == res.Resources[1].Annotations {
		t.Fatal("both resources share one annotations value")
	}
}

func TestDefaultMetadataSendsOnlyEmptyTags(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("meta")
	fastmcp.AddResource(s, "file:///r", says0("x"))

	got := listedResources(t, connect(t, s))

	if want := `{"_meta":{"fastmcp":{"tags":[]}},"mimeType":"text/plain","name":"file:///r","uri":"file:///r"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func readResult(t *testing.T, cs *mcp.ClientSession, uri string) *mcp.ReadResourceResult {
	t.Helper()
	res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCacheHintIsSentWithEachRead(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("meta", fastmcp.WithCache(time.Minute, "public"))
	fastmcp.AddResource(s, "file:///hinted", says0("x"), fastmcp.CacheHint(5*time.Second, "private"))
	fastmcp.AddResource(s, "file:///plain", says0("x"))
	fastmcp.AddResourceTemplate(s, "file:///t/{name}", says[nameParams]("x"), fastmcp.CacheHint(0, "public"))
	cs := connect(t, s)

	hinted := readResult(t, cs, "file:///hinted")
	plain := readResult(t, cs, "file:///plain")
	templated := readResult(t, cs, "file:///t/a")

	got := []any{hinted.TTLMs, hinted.CacheScope, plain.TTLMs, plain.CacheScope, templated.TTLMs, templated.CacheScope}
	want := []any{5000, "private", 60000, "public", 0, "public"}
	if wireJSON(t, got) != wireJSON(t, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAHandlerResultCacheHintBeatsTheOption(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("meta")
	fastmcp.AddResource(s, "file:///r", func(context.Context) (*mcp.ReadResourceResult, error) {
		res := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "file:///r", Text: "x"}}}
		res.TTLMs, res.CacheScope = 7000, "private"
		return res, nil
	}, fastmcp.CacheHint(time.Hour, "public"))

	res := readResult(t, connect(t, s), "file:///r")

	if res.TTLMs != 7000 || res.CacheScope != "private" {
		t.Fatalf("ttl %d, scope %q", res.TTLMs, res.CacheScope)
	}
}

func TestAHandlerResultCacheHintWorksWithoutTheOption(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("meta")
	fastmcp.AddResource(s, "file:///r", func(context.Context) (*mcp.ReadResourceResult, error) {
		res := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "file:///r", Text: "x"}}}
		res.TTLMs = 0
		res.CacheScope = "private"
		return res, nil
	})

	res := readResult(t, connect(t, s), "file:///r")

	if res.TTLMs != 0 || res.CacheScope != "private" {
		t.Fatalf("ttl %d, scope %q", res.TTLMs, res.CacheScope)
	}
}

func TestInvalidRegistrationOptionsPanic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		add  func(*fastmcp.Server)
		want string
	}{
		{"negative TTL", func(s *fastmcp.Server) {
			fastmcp.AddResource(s, "file:///r", says0("x"), fastmcp.CacheHint(-time.Second, "public"))
		}, `fastmcp: resource "file:///r": cache hint has a negative TTL`},
		{"bad scope", func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "file:///r/{name}", says[nameParams]("x"), fastmcp.CacheHint(time.Second, "shared"))
		}, `fastmcp: resource template "file:///r/{name}": cache scope "shared" must be "public" or "private"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := panicMessage(func() { tt.add(fastmcp.New("meta")) }); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAHandlerTTLWithoutAScopeBeatsTheOption(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("meta", fastmcp.WithCache(time.Minute, "public"))
	read := func(context.Context) (*mcp.ReadResourceResult, error) {
		res := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "file:///r", Text: "x"}}}
		res.TTLMs = 5000
		return res, nil
	}
	fastmcp.AddResource(s, "file:///r", read, fastmcp.CacheHint(time.Second, "private"))
	fastmcp.AddResource(s, "file:///plain", read)
	cs := connect(t, s)

	hinted := readResult(t, cs, "file:///r")
	plain := readResult(t, cs, "file:///plain")

	got := []any{hinted.TTLMs, hinted.CacheScope, plain.TTLMs, plain.CacheScope}
	if want := []any{5000, "public", 5000, "public"}; wireJSON(t, got) != wireJSON(t, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestUntaggedComponentsListEmptyTags(t *testing.T) {
	t.Parallel()
	leaf := publicServer()
	middle := fastmcp.New("middle")
	middle.Mount(leaf, fastmcp.WithNamespace("leaf"))
	root := fastmcp.New("root")
	root.Mount(middle, fastmcp.WithNamespace("middle"))
	for name, list := range map[string]listing{
		"tool": listedTools, "resource": listedResources,
		"template": listedTemplates, "prompt": listedPrompts,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, server := range []*fastmcp.Server{leaf, root} {
				if got := list(t, connect(t, server)); !strings.Contains(got, `"_meta":{"fastmcp":{"tags":[]}}`) {
					t.Errorf("missing empty tags in %s", got)
				}
			}
		})
	}
}
