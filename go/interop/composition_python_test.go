//go:build interop

package interop_test

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// compositionServeEnv makes the test binary serve compositionServer on
// stdio instead of running tests, so the Python client can start it.
const compositionServeEnv = "FASTMCP_INTEROP_SERVE_COMPOSITION"

const compositionScript = "testdata/composition_python.py"

func init() {
	if os.Getenv(compositionServeEnv) == "1" {
		if err := compositionServer().Run(context.Background()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}
}

type cityArgs struct {
	City string `json:"city"`
}

// compositionServer is a gateway with a tool of its own, a weather server
// mounted in the namespace weather, and the same server mounted again
// without one.
func compositionServer() *fastmcp.Server {
	weather := func() *fastmcp.Server {
		s := fastmcp.New("weather")
		fastmcp.AddTool(s, "forecast", func(_ context.Context, a cityArgs) (string, error) { return "Sunny in " + a.City, nil })
		fastmcp.AddResource(s, "data://cities", func(context.Context) (string, error) { return "London, Paris", nil })
		fastmcp.AddResourceTemplate(s, "data://cities/{city}", func(_ context.Context, a cityArgs) (string, error) {
			return "About " + a.City, nil
		})
		fastmcp.AddPrompt(s, "brief", func(_ context.Context, a cityArgs) (string, error) { return "Brief for " + a.City, nil })
		fastmcp.AddTool(s, "link", func(context.Context, none) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ResourceLink{URI: "data://cities", Name: "cities"}}}, nil
		})
		return s
	}
	gateway := fastmcp.New("Go Gateway")
	fastmcp.AddTool(gateway, "ping", func(context.Context, none) (string, error) { return "pong", nil })
	gateway.Mount(weather(), fastmcp.WithNamespace("weather"))
	gateway.Mount(weather(), fastmcp.WithToolNames(map[string]string{"forecast": "outlook"}))
	return gateway
}

func TestPythonClientListsAndCallsMountedComponents(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// G204: every argument is a constant of this test or the path of its
	// own binary.
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", compositionScript, self) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}

	want := map[string]any{
		"tools":                      []any{"link", "outlook", "ping", "weather_forecast", "weather_link"},
		"resources":                  []any{"data://cities", "data://weather/cities"},
		"templates":                  []any{"data://cities/{city}", "data://weather/cities/{city}"},
		"prompts":                    []any{"brief", "weather_brief"},
		"weather_forecast":           "Sunny in Oslo",
		"outlook":                    "Sunny in Lima",
		"weather_link":               "data://weather/cities",
		"data://weather/cities":      "London, Paris",
		"data://weather/cities/Rome": "About Rome",
		"weather_brief":              "Brief for Kyiv",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}
