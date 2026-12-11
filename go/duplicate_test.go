package fastmcp_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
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

	if len(list.Tools) != 1 || got != `{"content":[{"type":"text","text":"second"}],"structuredContent":{"result":"second"}}` {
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

// registerTwice registers a tool, a resource, a template, and a prompt
// twice each, first answering "first" and then "second", on a server with
// the given duplicate behavior.
func registerTwice(s *fastmcp.Server) {
	for _, text := range []string{"first", "second"} {
		fastmcp.AddTool(s, "greet", says[struct{}](text))
		fastmcp.AddResource(s, "config://greeting", returns(text, nil))
		fastmcp.AddResourceTemplate(s, "note://{id}", says[noteParams](text))
		fastmcp.AddPrompt(s, "review", says[struct{}](text))
	}
}

// servedTexts returns what the tool, the resource, the template, and the
// prompt that registerTwice registered answer.
func servedTexts(t *testing.T, s *fastmcp.Server) []string {
	t.Helper()
	tool := resultJSON(t, callTool(t, connect(t, s), "greet", nil))
	res, err := getPrompt(t, s, "review", nil)
	return []string{
		tool,
		readContents(t, s, "config://greeting").Text,
		readContents(t, s, "note://7").Text,
		promptText(t, res, err),
	}
}

func TestOnDuplicateChoosesWhichComponentServesAndWhetherToWarn(t *testing.T) {
	t.Parallel()
	first := []string{`{"content":[{"type":"text","text":"first"}],"structuredContent":{"result":"first"}}`, "first", "first", "user: first"}
	second := []string{`{"content":[{"type":"text","text":"second"}],"structuredContent":{"result":"second"}}`, "second", "second", "user: second"}
	warned := []string{"tool greet", "resource config://greeting", "resource template note://{id}", "prompt review"}
	cases := map[string]struct {
		opts     []fastmcp.ServerOption
		served   []string
		warnings []string
	}{
		"warn by default": {nil, second, warned},
		"warn":            {[]fastmcp.ServerOption{fastmcp.WithOnDuplicate(fastmcp.DuplicateWarn)}, second, warned},
		"replace":         {[]fastmcp.ServerOption{fastmcp.WithOnDuplicate(fastmcp.DuplicateReplace)}, second, nil},
		"ignore":          {[]fastmcp.ServerOption{fastmcp.WithOnDuplicate(fastmcp.DuplicateIgnore)}, first, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := newLogRecorder()
			s := fastmcp.New("dup", append(c.opts, logs.logger())...)
			registerTwice(s)

			got := servedTexts(t, s)

			if !slices.Equal(got, c.served) {
				t.Fatalf("served %q, want %q", got, c.served)
			}
			if w := logs.replaced(); !slices.Equal(w, c.warnings) {
				t.Fatalf("warnings %q, want %q", w, c.warnings)
			}
		})
	}
}

func TestOnDuplicateErrorPanicsAndKeepsTheFirst(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*fastmcp.Server){
		"tool":     func(s *fastmcp.Server) { fastmcp.AddTool(s, "greet", says[struct{}]("second")) },
		"resource": func(s *fastmcp.Server) { fastmcp.AddResource(s, "config://greeting", returns("second", nil)) },
		"template": func(s *fastmcp.Server) { fastmcp.AddResourceTemplate(s, "note://{id}", says[noteParams]("second")) },
		"prompt":   func(s *fastmcp.Server) { fastmcp.AddPrompt(s, "review", says[struct{}]("second")) },
	}
	for name, again := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("dup", fastmcp.WithOnDuplicate(fastmcp.DuplicateError))
			fastmcp.AddTool(s, "greet", says[struct{}]("first"))
			fastmcp.AddResource(s, "config://greeting", returns("first", nil))
			fastmcp.AddResourceTemplate(s, "note://{id}", says[noteParams]("first"))
			fastmcp.AddPrompt(s, "review", says[struct{}]("first"))

			msg := panicMessage(func() { again(s) })

			if !strings.Contains(msg, "already registered") {
				t.Fatalf("panic %q", msg)
			}
			if got := servedTexts(t, s); got[1] != "first" || got[3] != "user: first" {
				t.Fatalf("served %q", got)
			}
		})
	}
}

func TestOnDuplicateIgnoreKeepsTheFirstCompleter(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("dup", fastmcp.WithOnDuplicate(fastmcp.DuplicateIgnore))
	complete := func(values ...string) fastmcp.CompleteFunc {
		return func(context.Context, string, map[string]string) ([]string, error) { return values, nil }
	}
	fastmcp.AddPrompt(s, "review", says[reviewArgs]("first"), fastmcp.Complete("topic", complete("terse")))
	fastmcp.AddPrompt(s, "review", says[reviewArgs]("second"), fastmcp.Complete("topic", complete("verbose")))

	res, err := connect(t, s).Complete(t.Context(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: "review"},
		Argument: mcp.CompleteParamsArgument{Name: "topic", Value: ""},
	})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(res.Completion.Values, []string{"terse"}) {
		t.Fatalf("values %q", res.Completion.Values)
	}
}

func TestDuplicateErrorRefusesOneOfTwoConcurrentAdds(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("strict", fastmcp.WithOnDuplicate(fastmcp.DuplicateError))
	add := func() { fastmcp.AddTool(s, "t", func(context.Context, struct{}) (string, error) { return "", nil }) }
	panics := make(chan string, 2)
	var wg sync.WaitGroup
	wg.Go(func() { panics <- panicMessage(add) })
	wg.Go(func() { panics <- panicMessage(add) })

	wg.Wait()

	if first, second := <-panics, <-panics; (first == "") == (second == "") {
		t.Fatalf("panics %q and %q", first, second)
	}
}
