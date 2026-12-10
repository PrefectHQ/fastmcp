package fastmcp_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// lookingMiddleware records what look finds, for every request but
// server/discover.
type lookingMiddleware struct {
	fastmcp.BaseMiddleware
	look    func(context.Context) string
	journal *journal
}

func (m lookingMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method != "server/discover" {
		m.journal.add(m.look(ctx))
	}
	return next(ctx, method, req)
}

// farProvider serves a tool and a template that the server does not.
type farProvider struct{ fastmcp.BaseProvider }

func (farProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "remote", InputSchema: &jsonschema.Schema{Type: "object"}, Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []string{"far"}}}}}, nil
}

func (farProvider) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return []*mcp.ResourceTemplate{
		{Name: "early", URITemplate: "file:///docs/{a}"},
		{Name: "unparsable", URITemplate: "remote://{+path}"},
		{Name: "remote", URITemplate: "remote://{id}"},
	}, nil
}

// shown returns a function that describes what a lookup found.
func shown[T any](describe func(T) string) func(T, bool) string {
	return func(v T, ok bool) string {
		if !ok {
			return "not found"
		}
		return describe(v)
	}
}

func TestLookupsResolveComponentsFromAHook(t *testing.T) {
	t.Parallel()
	tool := func(name string) func(context.Context) string {
		return func(ctx context.Context) string {
			return shown(func(t *mcp.Tool) string { return fmt.Sprint(t.Name, " ", t.Meta["fastmcp"]) })(fastmcp.LookupTool(ctx, name))
		}
	}
	template := func(uri string) func(context.Context) string {
		return func(ctx context.Context) string {
			return shown(func(t *mcp.ResourceTemplate) string { return t.URITemplate })(fastmcp.LookupResourceTemplate(ctx, uri))
		}
	}
	tests := []struct {
		name string
		look func(context.Context) string
		want string
	}{
		{"the server's tool, with its tags", tool("echo"), "echo map[tags:[public]]"},
		{"a provider's tool", tool("remote"), "remote map[tags:[far]]"},
		{"no tool", tool("missing"), "not found"},
		{"a prompt", func(ctx context.Context) string {
			return shown(func(p *mcp.Prompt) string { return p.Name })(fastmcp.LookupPrompt(ctx, "greet"))
		}, "greet"},
		{"no prompt", func(ctx context.Context) string {
			return shown(func(p *mcp.Prompt) string { return p.Name })(fastmcp.LookupPrompt(ctx, "missing"))
		}, "not found"},
		{"a fixed resource", func(ctx context.Context) string {
			return shown(func(r *mcp.Resource) string { return r.URI })(fastmcp.LookupResource(ctx, "file:///readme"))
		}, "file:///readme"},
		{"no fixed resource", func(ctx context.Context) string {
			return shown(func(r *mcp.Resource) string { return r.URI })(fastmcp.LookupResource(ctx, "file:///docs/a"))
		}, "not found"},
		{"the server's template before a provider's that sorts first", template("file:///docs/a"), "file:///docs/{name}"},
		{"a provider's template", template("remote://42"), "remote://{id}"},
		{"no template", template("other://42"), "not found"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j := &journal{}
			s := newStocked(fastmcp.WithMiddleware(lookingMiddleware{look: tc.look, journal: j}))
			s.AddProvider(farProvider{})
			cs := connect(t, s)

			if _, err := cs.ListTools(t.Context(), nil); err != nil {
				t.Fatal(err)
			}

			if got := j.list(); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// hidingMiddleware hides every tool from tools/list.
type hidingMiddleware struct{ fastmcp.BaseMiddleware }

func (hidingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Tools = nil
	return res, nil
}

func TestALookupRunsNoMiddleware(t *testing.T) {
	t.Parallel()
	j := &journal{}
	looking := lookingMiddleware{journal: j, look: func(ctx context.Context) string {
		_, ok := fastmcp.LookupTool(ctx, "echo")
		return strconv.FormatBool(ok)
	}}
	recording := recordingMiddleware{name: "inner", journal: j}
	cs := connect(t, newStocked(fastmcp.WithMiddleware(looking, hidingMiddleware{}, recording)))
	start := len(j.list())

	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo"}); err != nil {
		t.Fatal(err)
	}

	want := []string{"true", "inner message tools/call", "inner request", "inner call tool", "inner call tool done"}
	if got := j.list()[start:]; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestLookupsWorkInAHandlerWithoutMiddleware(t *testing.T) {
	t.Parallel()
	var got []bool
	s := newStocked()
	fastmcp.AddTool(s, "look", func(ctx context.Context, _ struct{}) (string, error) {
		_, tool := fastmcp.LookupTool(ctx, "echo")
		_, prompt := fastmcp.LookupPrompt(ctx, "greet")
		_, resource := fastmcp.LookupResource(ctx, "file:///readme")
		_, template := fastmcp.LookupResourceTemplate(ctx, "file:///docs/a")
		got = append(got, tool, prompt, resource, template)
		return "", nil
	})

	if _, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "look"}); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, []bool{true, true, true, true}) {
		t.Fatalf("got %v", got)
	}
}

func TestALookupOutsideARequestFindsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	_, tool := fastmcp.LookupTool(ctx, "echo")
	_, prompt := fastmcp.LookupPrompt(ctx, "greet")
	_, resource := fastmcp.LookupResource(ctx, "file:///readme")
	_, template := fastmcp.LookupResourceTemplate(ctx, "file:///docs/a")

	if got := []bool{tool, prompt, resource, template}; !slices.Equal(got, []bool{false, false, false, false}) {
		t.Fatalf("got %v", got)
	}
}

// selfLookingProvider looks up its own tool while it lists it, and
// records whether it found it.
type selfLookingProvider struct {
	fastmcp.BaseProvider
	journal *journal
}

func (p selfLookingProvider) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	_, found := fastmcp.LookupTool(ctx, "mine")
	p.journal.add(strconv.FormatBool(found))
	return []*mcp.Tool{{Name: "mine", InputSchema: &jsonschema.Schema{Type: "object"}}}, nil
}

func TestALookupInsideTheListItReadsFindsNothing(t *testing.T) {
	t.Parallel()
	j := &journal{}
	s := fastmcp.New("looping", fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	s.AddProvider(selfLookingProvider{journal: j})

	res, err := connect(t, s).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// The list's own lookup finds the tool; the lookup that the inner
	// listing runs would list again without end, so it finds nothing.
	if got := j.list(); !slices.Equal(got, []string{"false", "true"}) || len(res.Tools) != 1 {
		t.Fatalf("the lookups found %q, and the list holds %d tools", got, len(res.Tools))
	}
}
