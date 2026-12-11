package fastmcp_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type themeArgs struct {
	Theme string `json:"theme"`
	Tone  string `json:"tone,omitempty"`
}

func themePrompt(context.Context, themeArgs) (string, error) { return "poem", nil }

type repoParams struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

func repoResource(context.Context, repoParams) (string, error) { return "readme", nil }

func complete(t *testing.T, s *fastmcp.Server, ref *mcp.CompleteReference, arg, value string, resolved map[string]string) (*mcp.CompleteResult, error) {
	t.Helper()
	params := &mcp.CompleteParams{Ref: ref, Argument: mcp.CompleteParamsArgument{Name: arg, Value: value}}
	if resolved != nil {
		params.Context = &mcp.CompleteContext{Arguments: resolved}
	}
	return connect(t, s).Complete(t.Context(), params)
}

func promptRef(name string) *mcp.CompleteReference {
	return &mcp.CompleteReference{Type: "ref/prompt", Name: name}
}

func templateRef(uri string) *mcp.CompleteReference {
	return &mcp.CompleteReference{Type: "ref/resource", URI: uri}
}

func startsWith(options ...string) fastmcp.CompleteFunc {
	return func(_ context.Context, value string, _ map[string]string) ([]string, error) {
		return slices.DeleteFunc(slices.Clone(options), func(o string) bool { return !strings.HasPrefix(o, value) }), nil
	}
}

func TestAServerWithoutCompletionDoesNotAdvertiseIt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("plain")
	fastmcp.AddPrompt(s, "poem", themePrompt)

	caps := connect(t, s).InitializeResult().Capabilities

	if caps.Completions != nil {
		t.Fatalf("got %+v", caps.Completions)
	}
}

func TestAServerWithoutCompletionAnswersMethodNotFound(t *testing.T) {
	t.Parallel()

	_, err := complete(t, fastmcp.New("plain"), promptRef("poem"), "theme", "", nil)

	if err == nil {
		t.Fatal("completed")
	}
}

func TestCompleteOptionsAnswerPromptArguments(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith("nature", "night", "love")))

	got, err := complete(t, s, promptRef("poem"), "theme", "n", nil)

	if err != nil || !slices.Equal(got.Completion.Values, []string{"nature", "night"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCompleteOptionsAnswerTemplateParameters(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", repoResource,
		fastmcp.Complete("repo", startsWith("fastmcp", "prefect")))

	got, err := complete(t, s, templateRef("github://{owner}/{repo}"), "repo", "p", nil)

	if err != nil || !slices.Equal(got.Completion.Values, []string{"prefect"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestACompleterSeesTheResolvedArguments(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", repoResource,
		fastmcp.Complete("repo", func(_ context.Context, _ string, resolved map[string]string) ([]string, error) {
			return []string{resolved["owner"] + "/repo"}, nil
		}))

	got, err := complete(t, s, templateRef("github://{owner}/{repo}"), "repo", "", map[string]string{"owner": "prefecthq"})

	if err != nil || !slices.Equal(got.Completion.Values, []string{"prefecthq/repo"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestTheServerWideHandlerAnswersWhatNoCompleterDoes(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(_ context.Context, req *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: []string{req.Ref.Name + ":" + req.Argument + ":" + req.Value + ":" + req.Arguments["tone"]}}, nil
	}))
	fastmcp.AddPrompt(s, "poem", themePrompt)

	got, err := complete(t, s, promptRef("poem"), "theme", "na", map[string]string{"tone": "dark"})

	if err != nil || !slices.Equal(got.Completion.Values, []string{"poem:theme:na:dark"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestACompleterWinsOverTheServerWideHandler(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: []string{"server"}}, nil
	}))
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith("argument")))

	got, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err != nil || !slices.Equal(got.Completion.Values, []string{"argument"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestNoCandidatesIsAnEmptyList(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return nil, nil
	}))

	fastmcp.AddPrompt(s, "poem", themePrompt)
	got, err := complete(t, s, promptRef("poem"), "x", "", nil)

	if err != nil || got.Completion.Values == nil || len(got.Completion.Values) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestAnUncompletedArgumentIsAnEmptyList(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith("nature")))

	got, err := complete(t, s, promptRef("poem"), "tone", "", nil)

	if err != nil || len(got.Completion.Values) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestMoreThanAHundredValuesAreTruncated(t *testing.T) {
	t.Parallel()
	many := make([]string, 250)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	s := fastmcp.New("complete")
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith(many...)))

	got, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	c := got.Completion
	if err != nil || len(c.Values) != 100 || c.Total != 250 || !c.HasMore {
		t.Fatalf("got %d values, total %d, more %v, %v", len(c.Values), c.Total, c.HasMore, err)
	}
}

func TestAHandlerKeepsItsOwnTotalWhenTruncated(t *testing.T) {
	t.Parallel()
	many := make([]string, 150)
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: many, Total: 9000}, nil
	}))

	fastmcp.AddPrompt(s, "poem", themePrompt)
	got, err := complete(t, s, promptRef("poem"), "x", "", nil)

	if err != nil || got.Completion.Total != 9000 || !got.Completion.HasMore {
		t.Fatalf("got %+v, %v", got.Completion, err)
	}
}

func TestAHandlerPassesPaginationHintsThrough(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: []string{"a"}, Total: 5, HasMore: true}, nil
	}))

	fastmcp.AddPrompt(s, "poem", themePrompt)
	got, err := complete(t, s, promptRef("poem"), "x", "", nil)

	if err != nil || got.Completion.Total != 5 || !got.Completion.HasMore {
		t.Fatalf("got %+v, %v", got.Completion, err)
	}
}

func TestCompletionErrorsReachTheClient(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme",
		func(context.Context, string, map[string]string) ([]string, error) {
			return nil, errors.New("backend down")
		}))

	_, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err == nil || !strings.Contains(err.Error(), "backend down") {
		t.Fatalf("got %v", err)
	}
}

func TestMaskedCompletionErrorsHideTheDetails(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithMaskErrorDetails())
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme",
		func(context.Context, string, map[string]string) ([]string, error) {
			return nil, errors.New("backend down")
		}))

	_, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err == nil || strings.Contains(err.Error(), "backend down") {
		t.Fatalf("got %v", err)
	}
}

func TestAMaskedCompletionErrorShowsAnError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithMaskErrorDetails())
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme",
		func(context.Context, string, map[string]string) ([]string, error) {
			return nil, fastmcp.Errorf("no such theme")
		}))

	_, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err == nil || !strings.Contains(err.Error(), "no such theme") {
		t.Fatalf("got %v", err)
	}
}

func TestACompleterForAnUnknownArgumentPanics(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		add  func(*fastmcp.Server)
	}{
		{"prompt", func(s *fastmcp.Server) {
			fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("nope", startsWith()))
		}},
		{"template", func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", repoResource, fastmcp.Complete("nope", startsWith()))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()

			tt.add(fastmcp.New("complete"))
		})
	}
}

func TestACompleterAfterServingStartsPanics(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	connect(t, s)
	defer func() {
		if recover() == nil {
			t.Fatal("did not panic")
		}
	}()

	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith()))
}

func TestACompleterAfterServingIsFineWhenCompletionIsAdvertised(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return nil, nil
	}))
	cs := connect(t, s)

	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith("nature")))

	got, err := cs.Complete(t.Context(), &mcp.CompleteParams{Ref: promptRef("poem"), Argument: mcp.CompleteParamsArgument{Name: "theme"}})
	if err != nil || !slices.Equal(got.Completion.Values, []string{"nature"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestARemovedTemplateAndPromptCanNoLongerBeCompleted(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return nil, nil
	}))
	fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", repoResource, fastmcp.Complete("repo", startsWith("a")))
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", startsWith("a")))
	s.RemoveResourceTemplate("github://{owner}/{repo}")
	s.RemovePrompt("poem")
	cs := connect(t, s)

	_, err1 := cs.Complete(t.Context(), &mcp.CompleteParams{Ref: templateRef("github://{owner}/{repo}"), Argument: mcp.CompleteParamsArgument{Name: "repo"}})
	_, err2 := cs.Complete(t.Context(), &mcp.CompleteParams{Ref: promptRef("poem"), Argument: mcp.CompleteParamsArgument{Name: "theme"}})

	if err1 == nil || err2 == nil {
		t.Fatalf("got %v, %v", err1, err2)
	}
}

func TestACompleteRequestWithoutARefIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return nil, nil
	}))

	_, err := connect(t, s).Complete(t.Context(), &mcp.CompleteParams{Argument: mcp.CompleteParamsArgument{Name: "x"}})

	if err == nil {
		t.Fatal("completed")
	}
}

func TestACompleterThatReturnsNothingGivesAnEmptyList(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme",
		func(context.Context, string, map[string]string) ([]string, error) { return nil, nil }))

	got, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err != nil || got.Completion.Values == nil || len(got.Completion.Values) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestACompleterOnAFixedResourcePanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("did not panic")
		}
	}()

	fastmcp.AddResource(fastmcp.New("complete"), "test://r", plainResource, fastmcp.Complete("x", startsWith()))
}

func panickingCompleter(context.Context, string, map[string]string) ([]string, error) {
	write := func(m map[string]int) { m["x"] = 1 }
	write(nil)
	return nil, nil
}

func TestAPanickingCompleterIsAnErrorNotACrash(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete")
	fastmcp.AddPrompt(s, "poem", themePrompt, fastmcp.Complete("theme", panickingCompleter))

	_, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Fatalf("got %v", err)
	}
}

func TestAPanickingHandlerIsAnErrorNotACrash(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		panic("boom")
	}))
	fastmcp.AddPrompt(s, "poem", themePrompt)

	_, err := complete(t, s, promptRef("poem"), "theme", "", nil)

	if err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Fatalf("got %v", err)
	}
}

func TestCompletingAnUnknownReferenceIsRefusedWithoutCallingTheHandler(t *testing.T) {
	t.Parallel()
	called := false
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		called = true
		return &fastmcp.Completion{Values: []string{"leak"}}, nil
	}))

	_, errPrompt := complete(t, s, promptRef("nope"), "x", "", nil)
	_, errTemplate := complete(t, s, templateRef("test://{nope}"), "x", "", nil)

	if errPrompt == nil || errTemplate == nil || called {
		t.Fatalf("got %v, %v, called %v", errPrompt, errTemplate, called)
	}
}

func TestReferencesFromProvidersAndTheSDKCanBeCompleted(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: []string{"ok"}}, nil
	}))
	s.AddProvider(fixedProvider{name: "p", prompts: []string{"provided"}, templates: []string{"test://{p}"}})
	s.MCP().AddPrompt(&mcp.Prompt{Name: "raw"}, nil)
	cs := connect(t, s)

	for _, ref := range []*mcp.CompleteReference{promptRef("provided"), promptRef("raw"), templateRef("test://{p}")} {
		got, err := cs.Complete(t.Context(), &mcp.CompleteParams{Ref: ref, Argument: mcp.CompleteParamsArgument{Name: "x"}})
		if err != nil || len(got.Completion.Values) != 1 {
			t.Fatalf("%+v: got %+v, %v", ref, got, err)
		}
	}
}

// A panic in a completer is logged with the method and the component the
// reference names, as a panic in a tool is.
func TestAPanickingCompleterIsLoggedWithItsMethodAndName(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		ref  *mcp.CompleteReference
		want string
	}{
		"prompt":   {promptRef("poem"), "poem"},
		"template": {templateRef("github://{owner}/{repo}"), "github://{owner}/{repo}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := newLogRecorder()
			s := fastmcp.New("complete", logs.logger(), fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
				panic("boom")
			}))
			fastmcp.AddPrompt(s, "poem", themePrompt)
			fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", repoResource)

			_, _ = complete(t, s, tt.ref, "theme", "", nil)

			attrs := map[string]string{}
			for r := range logs.errors() {
				r.Attrs(func(a slog.Attr) bool {
					attrs[a.Key] = a.Value.String()
					return true
				})
			}
			if attrs["method"] != "completion/complete" || attrs["name"] != tt.want || attrs["panic"] != "boom" {
				t.Fatalf("got %v", attrs)
			}
		})
	}
}
