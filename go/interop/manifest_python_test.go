//go:build interop

package interop_test

import (
	"cmp"
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

const manifestScript = "testdata/manifest_python.py"

type sumArgs struct {
	A int `json:"a"`
	B int `json:"b,omitempty" default:"2"`
}

type sumResult struct {
	Total int `json:"total"`
}

type pingArgs struct {
	Message string `json:"message"`
}

type pongResult struct {
	Reply string `json:"reply"`
}

type briefArgs struct {
	City string `json:"city"`
	Days string `json:"days,omitempty"`
}

// manifestServer is the server that manifest_python.py builds, in Go.
func manifestServer() *fastmcp.Server {
	s := fastmcp.New("Manifest Server",
		fastmcp.WithInstructions("Check the forecast before you plan."),
		fastmcp.WithVersion("2.0.1"),
		fastmcp.WithWebsiteURL("https://example.test/docs"),
		fastmcp.WithIcons(mcp.Icon{Source: "https://example.test/server.png", MIMEType: "image/png", Sizes: []string{"48x48"}}))
	fastmcp.AddTool(s, "add", func(_ context.Context, a sumArgs) (sumResult, error) { return sumResult{a.A + a.B}, nil },
		fastmcp.Description("Add two numbers."),
		fastmcp.Title("Add"),
		fastmcp.Tags("math"),
		fastmcp.ToolAnnotations(mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}),
		fastmcp.IdempotentHint(false),
		fastmcp.Meta(map[string]any{"cost": 1}),
		fastmcp.Icons(mcp.Icon{Source: "https://example.test/add.png"}))
	fastmcp.AddTool(s, "noop", func(context.Context, none) (pongResult, error) { return pongResult{}, nil })
	fastmcp.AddTool(s, "purge", func(context.Context, none) (pongResult, error) { return pongResult{"gone"}, nil },
		fastmcp.Description("Delete everything."),
		fastmcp.Authorize(fastmcp.RequireScopes("admin")))
	fastmcp.AddTool(s, "ping", func(_ context.Context, a pingArgs) (pongResult, error) { return pongResult{a.Message}, nil })
	fastmcp.AddResource(s, "data://config", func(context.Context) (string, error) { return "{}", nil },
		fastmcp.Name("config"),
		fastmcp.Description("The configuration."),
		fastmcp.MIMEType("application/json"),
		fastmcp.Title("Config"),
		fastmcp.Tags("settings"),
		fastmcp.ResourceAnnotations(mcp.Annotations{Audience: []mcp.Role{"user"}, Priority: 0.5}),
		fastmcp.Meta(map[string]any{"owner": "ops"}),
		fastmcp.Icons(mcp.Icon{Source: "https://example.test/config.png"}))
	fastmcp.AddResource(s, "data://least", func(context.Context) (string, error) { return "", nil },
		fastmcp.Name("least"),
		fastmcp.ResourceAnnotations(leastImportant()))
	fastmcp.AddResourceTemplate(s, "data://cities/{city}", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil },
		fastmcp.Name("city"),
		fastmcp.Description("One city."),
		fastmcp.MIMEType("text/plain"))
	fastmcp.AddPrompt(s, "brief", func(_ context.Context, a briefArgs) (string, error) { return a.City, nil },
		fastmcp.Description("Brief a city."),
		fastmcp.Title("Brief"),
		fastmcp.Tags("writing"),
		fastmcp.Meta(map[string]any{"tone": "dry"}))
	s.Mount(weatherServer(), fastmcp.WithNamespace("weather"))
	s.AddSkill(skills.Must(skills.FromFS(fstest.MapFS{
		"review/SKILL.md":     {Data: []byte("---\nname: review\ndescription: Review code.\n---\nRead it.\n")},
		"review/ref/guide.md": {Data: []byte("Use tests.\n")},
	}, "review")))
	return s
}

// leastImportant returns annotations whose priority is set to zero.
func leastImportant() mcp.Annotations {
	var a mcp.Annotations
	a.SetPriority(0)
	return a
}

// weatherServer is the server that manifest_python.py mounts as weather.
func weatherServer() *fastmcp.Server {
	w := fastmcp.New("weather")
	fastmcp.AddTool(w, "forecast", func(_ context.Context, a cityArgs) (pongResult, error) { return pongResult{a.City}, nil },
		fastmcp.Tags("sky"))
	fastmcp.AddResource(w, "data://cities", func(context.Context) (string, error) { return "London", nil }, fastmcp.Name("cities"))
	fastmcp.AddResourceTemplate(w, "data://cities/{city}", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil },
		fastmcp.Name("weather_city"))
	fastmcp.AddPrompt(w, "outlook", func(_ context.Context, a cityArgs) (string, error) { return a.City, nil })
	return w
}

// normalized parses a manifest and removes what legitimately differs
// between the two implementations:
//
//   - the environment names the implementation that produced the manifest;
//   - Go lists components sorted by name or URI, and Python in the order it
//     registered them, so each list is sorted by key;
func normalized(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("%v in %q", err, data)
	}
	delete(out, "environment")
	for _, kind := range []string{"tools", "prompts", "resources", "templates"} {
		items, _ := out[kind].([]any)
		slices.SortFunc(items, func(x, y any) int { return cmp.Compare(keyOf(x), keyOf(y)) })
	}
	return out
}

// keyOf returns the key of a manifest component.
func keyOf(component any) string {
	fields, _ := component.(map[string]any)
	key, _ := fields["key"].(string)
	return key
}

func TestManifestEqualsPythonInspect(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", manifestScript)
	cmd.Stderr = t.Output()
	python, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	goJSON, err := manifestServer().Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	got, want := normalized(t, goJSON), normalized(t, python)
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("Go manifest\n%s\nPython manifest\n%s", g, w)
	}
}
