package fastmcp_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// replaced returns the kind and key of each replacement warning recorded
// so far, as "kind key". Call it only after the server has stopped logging.
func (h logRecorder) replaced() []string {
	var got []string
	for range len(h.records) {
		r := <-h.records
		if r.Level != slog.LevelWarn {
			continue
		}
		var kind, key string
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "kind":
				kind = a.Value.String()
			case "key":
				key = a.Value.String()
			}
			return true
		})
		got = append(got, kind+" "+key)
	}
	return got
}

// says returns a handler that ignores its input and returns text.
func says[In any](text string) func(context.Context, In) (string, error) {
	return func(context.Context, In) (string, error) { return text, nil }
}

func TestDuplicateToolReplacesTheFirstAndWarns(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("dup", logs.logger())
	fastmcp.AddTool(s, "greet", says[struct{}]("first"))
	fastmcp.AddTool(s, "greet", says[struct{}]("second"))
	cs := connect(t, s)

	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := resultJSON(t, callTool(t, cs, "greet", nil))

	if len(list.Tools) != 1 || got != `{"content":[{"type":"text","text":"second"}]}` {
		t.Fatalf("tools %v, result %s", list.Tools, got)
	}
	if w := logs.replaced(); !slices.Equal(w, []string{"tool greet"}) {
		t.Fatalf("warnings %q", w)
	}
}

func TestDuplicateResourceReplacesTheFirstAndWarns(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("dup", logs.logger())
	fastmcp.AddResource(s, "config://greeting", returns("first", nil))
	fastmcp.AddResource(s, "config://greeting", returns("second", nil))

	list, err := connect(t, s).ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := readContents(t, s, "config://greeting")

	if len(list.Resources) != 1 || got.Text != "second" {
		t.Fatalf("resources %v, text %q", list.Resources, got.Text)
	}
	if w := logs.replaced(); !slices.Equal(w, []string{"resource config://greeting"}) {
		t.Fatalf("warnings %q", w)
	}
}

func TestDuplicateTemplateReplacesTheFirstAndWarns(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ uriTemplate, uri string }{
		"one segment":   {"note://{id}", "note://7"},
		"many segments": {"files://{id*}", "files://a/b"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := newLogRecorder()
			s := fastmcp.New("dup", logs.logger())
			fastmcp.AddResourceTemplate(s, tc.uriTemplate, says[noteParams]("first"))
			fastmcp.AddResourceTemplate(s, tc.uriTemplate, says[noteParams]("second"))

			list, err := connect(t, s).ListResourceTemplates(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			got := readContents(t, s, tc.uri)

			if len(list.ResourceTemplates) != 1 || list.ResourceTemplates[0].URITemplate != tc.uriTemplate || got.Text != "second" {
				t.Fatalf("templates %+v, text %q", list.ResourceTemplates[0], got.Text)
			}
			if w := logs.replaced(); !slices.Equal(w, []string{"resource template " + tc.uriTemplate}) {
				t.Fatalf("warnings %q", w)
			}
		})
	}
}

func TestDuplicatePromptReplacesTheFirstAndWarns(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("dup", logs.logger())
	fastmcp.AddPrompt(s, "review", says[struct{}]("first"))
	fastmcp.AddPrompt(s, "review", says[struct{}]("second"))

	list, err := connect(t, s).ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := getPrompt(t, s, "review", nil)

	if got := promptText(t, res, err); len(list.Prompts) != 1 || got != "user: second" {
		t.Fatalf("prompts %v, text %q", list.Prompts, got)
	}
	if w := logs.replaced(); !slices.Equal(w, []string{"prompt review"}) {
		t.Fatalf("warnings %q", w)
	}
}

func TestSameNameInDifferentKindsIsNotADuplicate(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("dup", logs.logger())
	fastmcp.AddTool(s, "x://y", says[struct{}]("tool"))
	fastmcp.AddPrompt(s, "x://y", says[struct{}]("prompt"))
	fastmcp.AddResource(s, "x://y", returns("resource", nil))

	if w := logs.replaced(); len(w) != 0 {
		t.Fatalf("warnings %q", w)
	}
}

func TestTemplateReplacedThroughMCPIsListedAsTheSDKHasIt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("dup")
	fastmcp.AddResourceTemplate(s, "git://{git-ref}", says[gitParams]("ours"))
	s.MCP().AddResourceTemplate(&mcp.ResourceTemplate{Name: "raw", URITemplate: "git://{git%2Dref}"},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{}, nil
		})

	list, err := connect(t, s).ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(list.ResourceTemplates) != 1 || list.ResourceTemplates[0].URITemplate != "git://{git%2Dref}" {
		t.Fatalf("templates %+v", list.ResourceTemplates[0])
	}
}
