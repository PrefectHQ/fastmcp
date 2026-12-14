package transform_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// brittle is a transform that serves the prompt secret as pub and the
// resource res://secret as res://pub, and fails or panics when it lists
// one component alone or none, as a catalog that needs a full list may.
type brittle struct {
	fastmcp.BaseTransform
	panic bool
}

func (b brittle) fail(n int) error {
	if n > 1 {
		return nil
	}
	if b.panic {
		panic("too few to list")
	}
	return errors.New("too few to list")
}

func (b brittle) ListPrompts(_ context.Context, ps []*mcp.Prompt) ([]*mcp.Prompt, error) {
	if err := b.fail(len(ps)); err != nil {
		return nil, err
	}
	out := make([]*mcp.Prompt, len(ps))
	for i, p := range ps {
		if p.Name == "secret" {
			renamed := *p
			renamed.Name = "pub"
			p = &renamed
		}
		out[i] = p
	}
	return out, nil
}

func (b brittle) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	switch req.Params.Name {
	case "secret":
		return nil, false, nil
	case "pub":
		params := *req.Params
		params.Name = "secret"
		renamed := *req
		renamed.Params = &params
		return next(ctx, &renamed)
	}
	return next(ctx, req)
}

func (b brittle) ListResources(_ context.Context, rs []*mcp.Resource) ([]*mcp.Resource, error) {
	if err := b.fail(len(rs)); err != nil {
		return nil, err
	}
	out := make([]*mcp.Resource, len(rs))
	for i, r := range rs {
		if r.URI == "res://secret" {
			renamed := *r
			renamed.URI = "res://pub"
			r = &renamed
		}
		out[i] = r
	}
	return out, nil
}

func (b brittle) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.ReadResourceFunc) (*mcp.ReadResourceResult, bool, error) {
	switch req.Params.URI {
	case "res://secret":
		return nil, false, nil
	case "res://pub":
		params := *req.Params
		params.URI = "res://secret"
		renamed := *req
		renamed.Params = &params
		return next(ctx, &renamed)
	}
	return next(ctx, req)
}

func TestABrittleTransformDoesNotServeWhatItsRulesHide(t *testing.T) {
	t.Parallel()
	for name, panics := range map[string]bool{"failing": false, "panicking": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := secretsServer()
			s.Disable(fastmcp.Match{Names: []string{"pub", "res://pub"}})
			cl := serve(t, s, brittle{panic: panics})
			if got := getPrompt(t, cl, "pub"); strings.Contains(got, "SECRET") {
				t.Errorf("get pub = %q, want an error", got)
			}
			if res, err := cl.ReadResource(t.Context(), "res://pub"); err == nil {
				t.Errorf("read res://pub = %q, want an error", res.Contents[0].Text)
			}
		})
	}
}

// listingOnly is a transform that serves the prompt secret as pub and the
// resource res://secret as res://pub in lists, and passes gets and reads
// of every name through, so the routing below finds the components under
// their own names.
type listingOnly struct{ brittle }

func (l listingOnly) ListPrompts(ctx context.Context, ps []*mcp.Prompt) ([]*mcp.Prompt, error) {
	if len(ps) < 2 {
		return ps, nil
	}
	return l.brittle.ListPrompts(ctx, ps)
}

func (l listingOnly) ListResources(ctx context.Context, rs []*mcp.Resource) ([]*mcp.Resource, error) {
	if len(rs) < 2 {
		return rs, nil
	}
	return l.brittle.ListResources(ctx, rs)
}

func (listingOnly) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	if req.Params.Name == "pub" {
		params := *req.Params
		params.Name = "secret"
		renamed := *req
		renamed.Params = &params
		return next(ctx, &renamed)
	}
	return next(ctx, req)
}

func (listingOnly) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.ReadResourceFunc) (*mcp.ReadResourceResult, bool, error) {
	if req.Params.URI == "res://pub" {
		params := *req.Params
		params.URI = "res://secret"
		renamed := *req
		renamed.Params = &params
		return next(ctx, &renamed)
	}
	return next(ctx, req)
}

func TestGetsAndReadsCheckTheServedForm(t *testing.T) {
	t.Parallel()
	s := secretsServer()
	s.Disable(fastmcp.Match{Names: []string{"pub", "res://pub"}})
	cl := serve(t, s, listingOnly{})
	if got := getPrompt(t, cl, "pub"); strings.Contains(got, "SECRET") {
		t.Errorf("get pub = %q, want an error", got)
	}
	if res, err := cl.ReadResource(t.Context(), "res://pub"); err == nil {
		t.Errorf("read res://pub = %q, want an error", res.Contents[0].Text)
	}
}

// startingWith returns the colors that start with value.
func startingWith(_ context.Context, value string, _ map[string]string) ([]string, error) {
	return slices.DeleteFunc([]string{"amber", "azure", "blue"}, func(c string) bool { return !strings.HasPrefix(c, value) }), nil
}

type colorArgs struct {
	Color string `json:"color"`
}

type promptAlias struct{ listingOnly }

func (promptAlias) ListPrompts(_ context.Context, ps []*mcp.Prompt) ([]*mcp.Prompt, error) {
	for _, p := range ps {
		if p.Name == "secret" {
			alias := *p
			alias.Name = "pub"
			return append(ps, &alias), nil
		}
	}
	return ps, nil
}

func TestPromptAliasKeepsItsCompleterWhenTheOriginalIsHidden(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("aliases")
	fastmcp.AddPrompt(s, "secret", func(context.Context, struct {
		Color string `json:"color,omitempty"`
	},
	) (string, error) {
		return "visible", nil
	}, fastmcp.Complete("color", startingWith))
	s.EnableOnly(fastmcp.Match{Keys: []string{"prompt:pub@"}})
	cl := serve(t, s, promptAlias{})
	if got := getPrompt(t, cl, "secret"); got != `calling "prompts/get": unknown prompt "secret"` {
		t.Errorf("get secret = %q, want unknown prompt", got)
	}
	if got := getPrompt(t, cl, "pub"); got != "visible" {
		t.Errorf("get pub = %q, want visible", got)
	}
	res, err := cl.Complete(t.Context(), &mcp.CompleteReference{Type: "ref/prompt", Name: "pub"}, "color", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Completion.Values, " "); got != "amber azure" {
		t.Errorf("complete = %q, want amber azure", got)
	}
}

func TestCompletionAnswersARenamedPromptByItsListedName(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		disabled string
		want     map[string]string
	}{
		"no rule": {"", map[string]string{"renamed": "amber azure", "secret": `unknown prompt "secret"`}},
		"new name disabled": {"renamed", map[string]string{
			"renamed": `unknown prompt "renamed"`, "secret": `unknown prompt "secret"`,
		}},
		"old name disabled": {"secret", map[string]string{"renamed": "amber azure", "secret": `unknown prompt "secret"`}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("complete")
			fastmcp.AddPrompt(s, "secret", func(context.Context, colorArgs) (string, error) { return "", nil }, fastmcp.Complete("color", startingWith))
			if c.disabled != "" {
				s.Disable(fastmcp.Match{Names: []string{c.disabled}})
			}
			cl := serve(t, s, renamePrompt{from: "secret", to: "renamed"})
			for ref, want := range c.want {
				got := ""
				res, err := cl.Complete(t.Context(), &mcp.CompleteReference{Type: "ref/prompt", Name: ref}, "color", "a", nil)
				if err != nil {
					got = err.Error()
				} else {
					got = strings.Join(res.Completion.Values, " ")
				}
				if !strings.Contains(got, want) {
					t.Errorf("complete %s = %q, want %q", ref, got, want)
				}
			}
		})
	}
}

type noteArgs struct {
	ID string `json:"id"`
}

// ownPrompt is a transform that serves a prompt of its own, extra.
type ownPrompt struct{ fastmcp.BaseTransform }

func (ownPrompt) ListPrompts(_ context.Context, ps []*mcp.Prompt) ([]*mcp.Prompt, error) {
	return append(ps, &mcp.Prompt{Name: "extra", Arguments: []*mcp.PromptArgument{{Name: "color"}}}), nil
}

func TestCompletionReachesTemplatesAndATransformsOwnPrompt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("complete", fastmcp.WithCompletion(func(context.Context, *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: []string{"from handler"}}, nil
	}))
	fastmcp.AddResourceTemplate(s, "note://{id}", func(context.Context, noteArgs) (string, error) { return "note", nil },
		fastmcp.Complete("id", startingWith))
	s.Disable(fastmcp.Match{Names: []string{"nothing"}})
	cl := serve(t, s, ownPrompt{})
	cases := map[string]struct {
		ref  *mcp.CompleteReference
		arg  string
		want string
	}{
		"template":           {&mcp.CompleteReference{Type: "ref/resource", URI: "note://{id}"}, "id", "amber azure"},
		"transform's prompt": {&mcp.CompleteReference{Type: "ref/prompt", Name: "extra"}, "color", "from handler"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := cl.Complete(t.Context(), c.ref, c.arg, "a", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(res.Completion.Values, " "); got != c.want {
				t.Errorf("complete = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAReadOfATemplatedResourceChecksTheServedTemplate(t *testing.T) {
	t.Parallel()
	s := secretsServer()
	fastmcp.AddResourceTemplate(s, "note://{id}", func(context.Context, noteArgs) (string, error) { return "NOTE", nil })
	s.Disable(fastmcp.Match{Names: []string{"note://{id}"}})
	if res, err := serve(t, s, listingOnly{}).ReadResource(t.Context(), "note://1"); err == nil {
		t.Errorf("read note://1 = %q, want an error", res.Contents[0].Text)
	}
}

// templateNames is a transform that names every template secret_note when
// it lists two or more, or fails then when fail is set.
type templateNames struct {
	fastmcp.BaseTransform
	fail bool
}

func (n templateNames) ListResourceTemplates(_ context.Context, ts []*mcp.ResourceTemplate) ([]*mcp.ResourceTemplate, error) {
	switch {
	case len(ts) < 2:
		return ts, nil
	case n.fail:
		return nil, errors.New("listing")
	}
	out := make([]*mcp.ResourceTemplate, len(ts))
	for i, t := range ts {
		named := *t
		named.Name = "secret_note"
		out[i] = &named
	}
	return out, nil
}

func TestAReadChecksTheTemplateAsTheFullListServesIt(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]bool{"named": false, "failing": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("templates")
			fastmcp.AddResourceTemplate(s, "note://{id}", func(context.Context, noteArgs) (string, error) { return "NOTE", nil })
			fastmcp.AddResourceTemplate(s, "memo://{id}", func(context.Context, noteArgs) (string, error) { return "MEMO", nil })
			s.Disable(fastmcp.Match{Names: []string{"secret_note"}})
			if res, err := serve(t, s, templateNames{fail: fail}).ReadResource(t.Context(), "note://1"); err == nil {
				t.Errorf("read note://1 = %q, want an error", res.Contents[0].Text)
			}
		})
	}
}
