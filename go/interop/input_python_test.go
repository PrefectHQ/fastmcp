//go:build interop

//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package interop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// inputServeEnv makes the test binary serve inputServer on stdio instead
// of running tests, so the Python client can start it.
const inputServeEnv = "FASTMCP_INTEROP_SERVE_INPUT"

const inputScript = "testdata/input_python.py"

func init() {
	if os.Getenv(inputServeEnv) == "1" {
		if err := inputServer().Run(context.Background()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}
}

type none struct{}

type ticket struct {
	Title    string   `json:"title" minlength:"3" maxlength:"80"`
	Contact  string   `json:"contact" format:"email"`
	Priority string   `json:"priority" enum:"low,high" enumtitles:"Low priority,High priority"`
	Areas    []string `json:"areas" enum:"api,ui,docs" minitems:"1"`
	Severity int      `json:"severity,omitempty" minimum:"1" maximum:"5"`
}

var environments = []fastmcp.Choice{{Value: "dev", Title: "Development"}, {Value: "stg", Title: "Staging"}, {Value: "prd", Title: "Production"}}

// inputServer has a tool for each kind of input request, a prompt, and a
// resource that ask the client.
func inputServer() *fastmcp.Server {
	s := fastmcp.New("Go Input")
	fastmcp.AddTool(s, "form", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.Elicit[ticket](ctx, "ticket", "Describe the problem")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%+v", a.Value), nil
	})
	fastmcp.AddTool(s, "confirm", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.ElicitValue[bool](ctx, "sure", "Sure?")
		return fmt.Sprint(a.Action, " ", a.Value), err
	})
	fastmcp.AddTool(s, "choice", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.ElicitChoice(ctx, "env", "Where?", environments...)
		return fmt.Sprint(a.Action, " ", a.Value), err
	})
	fastmcp.AddTool(s, "choices", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.ElicitChoices(ctx, "envs", "Where all?", environments...)
		return fmt.Sprint(a.Action, " ", a.Value), err
	})
	fastmcp.AddTool(s, "declined", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.ElicitValue[string](ctx, "skip", "Skip this one")
		return fmt.Sprintf("%s %q", a.Action, a.Value), err
	})
	fastmcp.AddTool(s, "url", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.ElicitURL(ctx, "link", "Sign in", "https://example.com/sign-in")
		return a.Action, err
	})
	fastmcp.AddTool(s, "sample", func(ctx context.Context, _ none) (string, error) {
		a, ok := fastmcp.InputResponse[*mcp.CreateMessageResult](ctx, "q")
		if !ok {
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"q": sampleParams()})
		}
		text, _ := a.Content.(*mcp.TextContent)
		return text.Text, nil
	})
	fastmcp.AddTool(s, "roots", func(ctx context.Context, _ none) (string, error) {
		a, ok := fastmcp.InputResponse[*mcp.ListRootsResult](ctx, "roots")
		if !ok {
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"roots": &mcp.ListRootsParams{}})
		}
		return rootURIs(a), nil
	})
	fastmcp.AddTool(s, "everything", func(ctx context.Context, _ none) (string, error) {
		name, hasName := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "name")
		sampled, hasSample := fastmcp.InputResponse[*mcp.CreateMessageResult](ctx, "q")
		roots, hasRoots := fastmcp.InputResponse[*mcp.ListRootsResult](ctx, "roots")
		if !hasName || !hasSample || !hasRoots {
			return "", fastmcp.NeedInput(mcp.InputRequestMap{
				"name": &mcp.ElicitParams{Mode: "form", Message: "Name?", RequestedSchema: map[string]any{
					"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}, "required": []string{"value"},
				}},
				"q":     sampleParams(),
				"roots": &mcp.ListRootsParams{},
			})
		}
		text, _ := sampled.Content.(*mcp.TextContent)
		return fmt.Sprintf("%v / %s / %s", name.Content["value"], text.Text, rootURIs(roots)), nil
	})
	fastmcp.AddPrompt(s, "review", func(ctx context.Context, _ none) (string, error) {
		a, err := fastmcp.ElicitValue[string](ctx, "focus", "What should the review focus on?")
		return "Review for " + a.Value, err
	})
	fastmcp.AddResource(s, "notes://today", func(ctx context.Context) (string, error) {
		a, err := fastmcp.ElicitValue[int](ctx, "count", "How many notes?")
		return fmt.Sprintf("%d notes", a.Value), err
	})
	return s
}

func sampleParams() *mcp.CreateMessageParams {
	return &mcp.CreateMessageParams{
		Messages:  []*mcp.SamplingMessage{{Role: "user", Content: fastmcp.Text("ping")}},
		MaxTokens: 10,
	}
}

func rootURIs(a *mcp.ListRootsResult) string {
	uris := make([]string, len(a.Roots))
	for i, r := range a.Roots {
		uris[i] = r.URI
	}
	return strings.Join(uris, ",")
}

type inputRun struct {
	Results map[string]string `json:"results"`
	Asked   []struct {
		Mode    string `json:"mode"`
		Message string `json:"message"`
	} `json:"asked"`
}

func TestPythonClientAnswersEveryKindOfGoInputRequest(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// G204: every argument is a constant of this test or the path of its
	// own binary.
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", inputScript, self) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got inputRun
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}

	want := map[string]string{
		"tool form":       "{Title:Login fails Contact:ada@example.com Priority:high Areas:[api docs] Severity:4}",
		"tool confirm":    "accept true",
		"tool choice":     "accept prd",
		"tool choices":    "accept [dev stg]",
		"tool declined":   `decline ""`,
		"tool url":        "accept",
		"tool sample":     "echo ping",
		"tool roots":      "file:///work,file:///home",
		"tool everything": "Ada / echo ping / file:///work,file:///home",
		"prompt review":   "Review for Ada",
		"resource notes":  "7 notes",
	}
	if !maps.Equal(got.Results, want) {
		t.Fatalf("got %q\nwant %q", got.Results, want)
	}
	modes := map[string]int{}
	for _, asked := range got.Asked {
		modes[asked.Mode]++
	}
	if modes["form"] != 8 || modes["url"] != 1 {
		t.Fatalf("the client was asked %v", modes)
	}
}
