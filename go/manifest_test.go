package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
	"github.com/prefectlabs/fastmcp-go/transform"
)

var updateManifest = flag.Bool("update-manifest", false, "rewrite testdata/manifest.golden.json from the server's manifest")

type sumArgs struct {
	A int `json:"a"`
	B int `json:"b,omitempty" default:"2"`
}

type sumResult struct {
	Total int `json:"total"`
}

// manifestServer is a server that uses every part of a manifest: its own
// components with metadata, one that auth checks hide from a caller with
// no token, a skill, a mounted server under a namespace, and a provider.
func manifestServer() *fastmcp.Server {
	s := fastmcp.New("Field Desk",
		fastmcp.WithInstructions("Check the forecast before you plan."),
		fastmcp.WithVersion("2.0.1"),
		fastmcp.WithWebsiteURL("https://example.test/docs"),
		fastmcp.WithIcons(mcp.Icon{Source: "https://example.test/server.png", MIMEType: "image/png", Sizes: []string{"48x48"}}))
	fastmcp.AddTool(s, "add", func(_ context.Context, a sumArgs) (sumResult, error) { return sumResult{a.A + a.B}, nil },
		fastmcp.Description("Add two numbers."),
		fastmcp.Title("Add"),
		fastmcp.Tags("math", "basic"),
		fastmcp.ToolAnnotations(mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}),
		fastmcp.Meta(map[string]any{"cost": 1}),
		fastmcp.Icons(mcp.Icon{Source: "https://example.test/add.png", Theme: mcp.IconThemeDark}))
	fastmcp.AddTool(s, "noop", noop,
		fastmcp.ReadOnlyHint(false),
		fastmcp.IdempotentHint(true))
	fastmcp.AddTool(s, "purge", noop,
		fastmcp.Description("Delete everything."),
		fastmcp.Authorize(fastmcp.RequireScopes("admin")))
	fastmcp.AddResource(s, "data://config", func(context.Context) (string, error) { return "{}", nil },
		fastmcp.Name("config"),
		fastmcp.Description("The configuration."),
		fastmcp.MIMEType("application/json"),
		fastmcp.Tags("settings"),
		fastmcp.ResourceAnnotations(mcp.Annotations{Audience: []mcp.Role{"user"}, LastModified: "2026-01-02T03:04:05Z"}),
		fastmcp.Meta(map[string]any{"owner": "ops"}))
	var least mcp.Annotations
	least.SetPriority(0)
	fastmcp.AddResource(s, "data://least", returns("", nil), fastmcp.ResourceAnnotations(least))
	fastmcp.AddResourceTemplate(s, "data://cities/{city}", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil },
		fastmcp.Name("city"),
		fastmcp.Description("One city."))
	fastmcp.AddPrompt(s, "brief", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil },
		fastmcp.Description("Brief a city."),
		fastmcp.Tags("writing"))
	s.AddSkill(skills.Must(skills.New("review", "Review code.", "Read it.\n", nil)))

	weather := fastmcp.New("weather")
	fastmcp.AddTool(weather, "forecast", func(_ context.Context, a cityArgs) (string, error) { return "Sunny in " + a.City, nil },
		fastmcp.Tags("sky"))
	fastmcp.AddResource(weather, "data://cities", returns("London", nil))
	fastmcp.AddResourceTemplate(weather, "data://cities/{city}", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil },
		fastmcp.Meta(map[string]any{"fastmcp": map[string]any{"owner": "sky"}}))
	fastmcp.AddPrompt(weather, "outlook", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil })
	s.Mount(weather, fastmcp.WithNamespace("weather"))
	return s
}

func TestManifestMatchesGolden(t *testing.T) {
	t.Parallel()
	got, err := manifestServer().Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/manifest.golden.json"
	if *updateManifest {
		if err = os.WriteFile(golden, append(got, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	// The environment names this module and SDK, which change with every
	// release.
	if g, w := withoutEnvironment(t, got), withoutEnvironment(t, want); string(g) != string(w) {
		t.Errorf("manifest differs from %s (rerun with -update-manifest to accept)\ngot:\n%s", golden, got)
	}
}

// withoutEnvironment returns the manifest without its environment part.
func withoutEnvironment(t *testing.T, manifest []byte) []byte {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "environment")
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestManifestEnvironmentNamesTheVersions(t *testing.T) {
	t.Parallel()
	got, err := fastmcp.New("empty").Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Environment map[string]string }
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	// Test binaries built by some Go releases carry no module list, so the
	// SDK version is read from a real build in TestSDKVersion.
	if doc.Environment["fastmcp"] != fastmcp.Version() || doc.Environment["mcp"] == "" {
		t.Errorf("environment is %v, want this module's version and an SDK version", doc.Environment)
	}
}

func TestManifestOfAnEmptyServerHasEmptyLists(t *testing.T) {
	t.Parallel()
	got, err := fastmcp.New("empty").Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"tools", "prompts", "resources", "templates"} {
		if list, ok := doc[kind].([]any); !ok || len(list) != 0 {
			t.Errorf("%s is %v, want an empty list", kind, doc[kind])
		}
	}
}

func TestManifestLeavesTheServerAbleToAddSkills(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("later")
	if _, err := s.Manifest(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.AddSkill(skills.Must(skills.New("review", "Review code.", "Read it.\n", nil)))
}

// failingList is middleware whose list hooks fail for one kind.
type failingList struct {
	fastmcp.BaseMiddleware
	kind string
}

var errListFailed = errors.New("list failed")

func (f failingList) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	if f.kind == "tools" {
		return nil, errListFailed
	}
	return next(ctx, req)
}

func (f failingList) OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next fastmcp.CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	if f.kind == "prompts" {
		return nil, errListFailed
	}
	return next(ctx, req)
}

func (f failingList) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next fastmcp.CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	if f.kind == "resources" {
		return nil, errListFailed
	}
	return next(ctx, req)
}

func (f failingList) OnListResourceTemplates(ctx context.Context, req *mcp.ListResourceTemplatesRequest, next fastmcp.CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error) {
	if f.kind == "templates" {
		return nil, errListFailed
	}
	return next(ctx, req)
}

func TestManifestReportsAListThatFails(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"tools", "prompts", "resources", "templates"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("failing", fastmcp.WithMiddleware(failingList{kind: kind}))
			if _, err := s.Manifest(t.Context()); !errors.Is(err, errListFailed) {
				t.Errorf("Manifest returned %v, want %v", err, errListFailed)
			}
		})
	}
}

func TestManifestReportsMetaThatIsNotJSON(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("bad")
	fastmcp.AddTool(s, "tool", noop, fastmcp.Meta(map[string]any{"channel": make(chan int)}))
	if _, err := s.Manifest(t.Context()); err == nil {
		t.Error("Manifest returned no error for a _meta that is not JSON")
	}
}

// oddProvider serves components built by hand, with the shapes that the
// registration functions do not make.
type oddProvider struct{ fastmcp.BaseProvider }

func (oddProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{
		Name:        "bare",
		Annotations: &mcp.ToolAnnotations{Title: "Bare", DestructiveHint: new(true), IdempotentHint: true},
		Meta:        mcp.Meta{"fastmcp": map[string]any{"tags": []string{"x"}, "extra": 1}},
	}}, nil
}

func (oddProvider) ListResources(context.Context) ([]*mcp.Resource, error) {
	least := &mcp.Annotations{}
	least.SetPriority(0)
	return []*mcp.Resource{{Name: "least", URI: "data://least", Annotations: least}}, nil
}

func (oddProvider) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return []*mcp.ResourceTemplate{{Name: "odd", URITemplate: "data://{not a name}"}}, nil
}

func (oddProvider) ListPrompts(context.Context) ([]*mcp.Prompt, error) {
	return []*mcp.Prompt{{
		Name:      "ask",
		Arguments: []*mcp.PromptArgument{{Name: "topic", Title: "Topic", Description: "What to ask about.", Required: true}},
	}}, nil
}

func TestManifestShowsWhatAProviderServes(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("odd")
	s.AddProvider(oddProvider{})
	got, err := s.Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Tools []struct {
			InputSchema map[string]any `json:"input_schema"`
			Annotations map[string]any
			Tags        []string
			Meta        map[string]map[string]any
		}
		Resources []struct{ Annotations map[string]any }
		Templates []struct{ Parameters any }
		Prompts   []struct{ Arguments []map[string]any }
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	tool := doc.Tools[0]
	tests := []struct {
		name      string
		got, want any
	}{
		{"input schema", tool.InputSchema, map[string]any{}},
		{"tool annotations", tool.Annotations, map[string]any{
			"title": "Bare", "read_only_hint": nil, "destructive_hint": true, "idempotent_hint": true, "open_world_hint": nil,
		}},
		{"tags", tool.Tags, []string{"x"}},
		{"meta the author set in the fastmcp namespace", tool.Meta, map[string]map[string]any{"fastmcp": {"extra": 1.0}}},
		{"a priority of zero", doc.Resources[0].Annotations, map[string]any{"audience": nil, "priority": 0.0, "last_modified": nil}},
		{"parameters of a template that does not parse", doc.Templates[0].Parameters, nil},
		{"prompt arguments", doc.Prompts[0].Arguments, []map[string]any{
			{"name": "topic", "title": "Topic", "description": "What to ask about.", "required": true},
		}},
	}
	for _, tt := range tests {
		if !reflect.DeepEqual(tt.got, tt.want) {
			t.Errorf("%s is %v, want %v", tt.name, tt.got, tt.want)
		}
	}
}

func TestManifestReportsAnInputSchemaThatIsNotAnObject(t *testing.T) {
	t.Parallel()
	for name, schema := range map[string]any{"channel": make(chan int), "array": []int{1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("bad")
			s.AddProvider(inputSchemaProvider{schema: schema})
			if _, err := s.Manifest(t.Context()); err == nil {
				t.Error("Manifest returned no error")
			}
		})
	}
}

// inputSchemaProvider serves one tool with the given input schema.
type inputSchemaProvider struct {
	fastmcp.BaseProvider
	schema any
}

func (p inputSchemaProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "odd", InputSchema: p.schema}}, nil
}

func manifestToolHints(t *testing.T, s *fastmcp.Server, name string) map[string]any {
	t.Helper()
	got, err := s.Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Tools []struct {
			Name        string
			Annotations map[string]any
		}
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Tools) != 1 || doc.Tools[0].Name != name {
		t.Fatalf("got %v, want one tool named %q", doc.Tools, name)
	}
	return doc.Tools[0].Annotations
}

func TestManifestForgetsTheHintsOfARemovedTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("hints")
	fastmcp.AddTool(s, "noop", noop, fastmcp.ReadOnlyHint(false))
	s.RemoveTool("noop")
	fastmcp.AddTool(s, "noop", noop, fastmcp.ToolAnnotations(mcp.ToolAnnotations{Title: "Noop"}))

	if hint := manifestToolHints(t, s, "noop")["read_only_hint"]; hint != nil {
		t.Errorf("read_only_hint is %v after the tool was replaced, want null", hint)
	}
}

func TestManifestTracksTheAnnotationsOfTheServedTool(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		replace  *mcp.ToolAnnotations
		readOnly any
	}{
		{"renamed", nil, false},
		{"replaced annotations", &mcp.ToolAnnotations{Title: "new"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("hints")
			fastmcp.AddTool(s, "ship", noop, fastmcp.ReadOnlyHint(false))
			fastmcp.AddTool(s, "deliver", noop, fastmcp.IdempotentHint(false))
			s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"ship": {Name: "send"}}))
			s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"send": {Name: "deliver", Annotations: tc.replace}}))

			hints := manifestToolHints(t, s, "deliver")
			if hints["read_only_hint"] != tc.readOnly || hints["idempotent_hint"] != nil {
				t.Errorf("got %v, want read_only_hint=%v and idempotent_hint=null", hints, tc.readOnly)
			}
		})
	}
}

func TestManifestRestoresTheHintsOfTheShadowedTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("hints")
	fastmcp.AddTool(s, "ship", noop, fastmcp.ReadOnlyHint(false))
	fastmcp.AddTool(s, "deliver", noop, fastmcp.IdempotentHint(false))
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"ship": {Name: "deliver"}}))
	s.RemoveTool("ship")

	hints := manifestToolHints(t, s, "deliver")

	if hints["read_only_hint"] != nil || hints["idempotent_hint"] != false {
		t.Errorf("got %v, want read_only_hint=null and idempotent_hint=false", hints)
	}
}

func TestManifestKeepsTheHintsOfTheListedVersionAfterARename(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("versions")
	fastmcp.AddTool(s, "ship", noop, fastmcp.Versioned("2"), fastmcp.ReadOnlyHint(false))
	fastmcp.AddTool(s, "ship", noop, fastmcp.Versioned("1"), fastmcp.IdempotentHint(false))
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"ship": {Name: "deliver"}}))

	hints := manifestToolHints(t, s, "deliver")
	if hints["read_only_hint"] != false || hints["idempotent_hint"] != nil {
		t.Errorf("got %v, want read_only_hint=false and idempotent_hint=null", hints)
	}
}

func TestManifestAddsEmptyTagsForMountedProviderResources(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	child.AddProvider(oddProvider{})
	parent := fastmcp.New("parent")
	parent.Mount(child)
	raw, err := parent.Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Resources []struct{ Meta mcp.Meta } }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if got := wireJSON(t, doc.Resources[0].Meta); got != `{"fastmcp":{"tags":[]}}` {
		t.Fatalf("got %s", got)
	}
}
