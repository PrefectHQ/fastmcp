package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// versionedServer has versions 1.0 and 2.0 of a tool, a prompt, a fixed
// resource, and a template, each answering with its version. Version 2.0
// of each is tagged beta, and admin-only when guarded is set.
func versionedServer(guarded bool) *fastmcp.Server {
	s := fastmcp.New("versions", withTestStateKey(), quiet())
	for _, v := range []string{"1.0", "2.0"} {
		var toolOpts []fastmcp.ToolOption
		var resourceOpts []fastmcp.ResourceOption
		var promptOpts []fastmcp.PromptOption
		if v == "2.0" {
			toolOpts = append(toolOpts, fastmcp.Tags("beta"))
			resourceOpts = append(resourceOpts, fastmcp.Tags("beta"))
			promptOpts = append(promptOpts, fastmcp.Tags("beta"))
			if guarded {
				toolOpts, resourceOpts, promptOpts = append(toolOpts, needsAdmin), append(resourceOpts, needsAdmin), append(promptOpts, needsAdmin)
			}
		}
		fastmcp.AddTool(s, "t", func(context.Context, struct{}) (string, error) { return v, nil }, append(toolOpts, fastmcp.Versioned(v))...)
		fastmcp.AddPrompt(s, "p", func(context.Context, topicArgs) (string, error) { return v, nil }, append(promptOpts, fastmcp.Versioned(v))...)
		fastmcp.AddResource(s, "data://r", func(context.Context) (string, error) { return v, nil }, append(resourceOpts, fastmcp.Versioned(v))...)
		fastmcp.AddResourceTemplate(s, "data://t/{id}", func(context.Context, idParams) (string, error) { return v, nil }, append(resourceOpts, fastmcp.Versioned(v))...)
	}
	return s
}

// versionMeta asks for version, or for none when it is nil.
func versionMeta(version any) mcp.Meta {
	if version == nil {
		return nil
	}
	return mcp.Meta{"fastmcp": map[string]any{"version": version}}
}

// reached returns the version each kind of component answers with, for
// a request that asks for version.
func reached(t *testing.T, cs *mcp.ClientSession, version any) []string {
	t.Helper()
	ctx := t.Context()
	meta := versionMeta(version)
	text := func(res any, err error) string {
		if err != nil {
			return "unknown"
		}
		var content mcp.Content
		switch r := res.(type) {
		case *mcp.CallToolResult:
			content = r.Content[0]
		case *mcp.GetPromptResult:
			content = r.Messages[0].Content
		case *mcp.ReadResourceResult:
			return r.Contents[0].Text
		}
		text, _ := content.(*mcp.TextContent)
		return text.Text
	}
	return []string{
		text(cs.CallTool(ctx, &mcp.CallToolParams{Meta: meta, Name: "t", Arguments: map[string]any{}})),
		text(cs.GetPrompt(ctx, &mcp.GetPromptParams{Meta: meta, Name: "p", Arguments: map[string]string{"topic": "x"}})),
		text(cs.ReadResource(ctx, &mcp.ReadResourceParams{Meta: meta, URI: "data://r"})),
		text(cs.ReadResource(ctx, &mcp.ReadResourceParams{Meta: meta, URI: "data://t/1"})),
	}
}

func TestARequestReachesTheNewestVersionOrTheOneItNames(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		version any
		want    string
	}{
		"none":              {nil, "2.0"},
		"one version":       {"1.0", "1.0"},
		"a v-prefixed one":  {"v1", "1.0"},
		"a range":           {map[string]any{"lt": "2.0"}, "1.0"},
		"a range from":      {map[string]any{"gte": "1.5"}, "2.0"},
		"an unknown one":    {"3.0", "unknown"},
		"a malformed range": {map[string]any{"lt": 2}, "2.0"},
		"a number":          {2, "2.0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := reached(t, connect(t, versionedServer(false)), c.version)
			for _, v := range got {
				if v != c.want {
					t.Fatalf("got %q, want %q", got, c.want)
				}
			}
		})
	}
}

func TestADisabledOrDeniedNewestVersionFallsBackUnlessOneIsNamed(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		build   func() *fastmcp.Server
		token   string
		version any
		want    string
	}{
		"disabled by tag": {func() *fastmcp.Server {
			s := versionedServer(false)
			s.Disable(fastmcp.Match{Tags: []string{"beta"}})
			return s
		}, "", nil, "1.0"},
		"disabled by version": {func() *fastmcp.Server {
			s := versionedServer(false)
			s.Disable(fastmcp.Match{Version: &fastmcp.VersionSpec{GTE: "2"}})
			return s
		}, "", nil, "1.0"},
		"disabled by key, named": {func() *fastmcp.Server {
			s := versionedServer(false)
			s.Disable(fastmcp.Match{Keys: []string{"tool:t@2.0", "prompt:p@2.0", "resource:data://r@2.0", "template:data://t/{id}@2.0"}})
			return s
		}, "", "2.0", "unknown"},
		"denied":        {func() *fastmcp.Server { return versionedServer(true) }, "read", nil, "1.0"},
		"denied, named": {func() *fastmcp.Server { return versionedServer(true) }, "read", "2.0", "unknown"},
		"allowed":       {func() *fastmcp.Server { return versionedServer(true) }, "admin", nil, "2.0"},
		"filtered": {func() *fastmcp.Server {
			s := versionedServer(false)
			s.AddVersionFilter(fastmcp.VersionFilter{LT: "2"})
			return s
		}, "", nil, "1.0"},
		"filtered, ranged": {func() *fastmcp.Server {
			s := versionedServer(false)
			s.AddVersionFilter(fastmcp.VersionFilter{LT: "2"})
			return s
		}, "", map[string]any{"gte": "1"}, "1.0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := reached(t, connectAs(t, c.build(), c.token), c.version)
			for _, v := range got {
				if v != c.want {
					t.Fatalf("got %q, want %q", got, c.want)
				}
			}
		})
	}
}

func TestListsShowTheNewestUsableVersionWithTheOthers(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		token string
		want  string
	}{
		"denied the newest": {"read", "map[tags:[] version:1.0 versions:[1.0]]"},
		"allowed":           {"admin", "map[tags:[beta] version:2.0 versions:[2.0 1.0]]"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connectAs(t, versionedServer(true), c.token)
			tools, err := cs.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			templates, err := cs.ListResourceTemplates(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}

			got := []string{fmt.Sprint(tools.Tools[0].Meta["fastmcp"]), fmt.Sprint(templates.ResourceTemplates[0].Meta["fastmcp"])}

			if got[0] != c.want || got[1] != c.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestMixingVersionedAndUnversionedPanics(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*fastmcp.Server){
		"versioned after unversioned": func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", hello)
			fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1"))
		},
		"unversioned after versioned": func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1"))
			fastmcp.AddTool(s, "t", hello)
		},
		"a version with @":         func(*fastmcp.Server) { fastmcp.Versioned("1@2") },
		"an empty version":         func(*fastmcp.Server) { fastmcp.Versioned("") },
		"a filter without a range": func(s *fastmcp.Server) { s.AddVersionFilter(fastmcp.VersionFilter{}) },
		"the reserved name":        func(s *fastmcp.Server) { fastmcp.AddTool(s, "fastmcp.list-changed", hello, fastmcp.Versioned("1")) },
		"a duplicate version, error": func(*fastmcp.Server) {
			s := fastmcp.New("s", fastmcp.WithOnDuplicate(fastmcp.DuplicateError))
			fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1"))
			fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1"))
		},
	}
	for name, add := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			add(fastmcp.New("s", quiet()))
		})
	}
}

func TestADuplicateVersionFollowsTheDuplicateBehavior(t *testing.T) {
	t.Parallel()
	cases := map[fastmcp.DuplicateBehavior]string{
		fastmcp.DuplicateWarn:    "second",
		fastmcp.DuplicateReplace: "second",
		fastmcp.DuplicateIgnore:  "first",
	}
	for behavior, want := range cases {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("s", quiet(), fastmcp.WithOnDuplicate(behavior))
			fastmcp.AddTool(s, "t", func(context.Context, struct{}) (string, error) { return "first", nil }, fastmcp.Versioned("1"))
			fastmcp.AddTool(s, "t", func(context.Context, struct{}) (string, error) { return "second", nil }, fastmcp.Versioned("1"))

			res, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "t", Arguments: map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}

			if got, _ := res.Content[0].(*mcp.TextContent); got.Text != want {
				t.Fatalf("got %q", got.Text)
			}
		})
	}
}

func TestRemovingVersions(t *testing.T) {
	t.Parallel()
	s := versionedServer(false)
	cs := connect(t, s)

	removedOne := s.RemoveToolVersion("t", "2.0")
	afterOne := reached(t, cs, nil)[0]
	unknownVersion := s.RemoveToolVersion("t", "9") || s.RemoveToolVersion("t", "")
	removedAll := s.RemoveTool("t") && s.RemovePrompt("p") && s.RemoveResource("data://r") && s.RemoveResourceTemplate("data://t/{id}")
	afterAll := reached(t, cs, nil)

	if !removedOne || afterOne != "1.0" || unknownVersion || !removedAll || strings.Join(afterAll, ",") != "unknown,unknown,unknown,unknown" {
		t.Fatalf("%v %q %v %v %q", removedOne, afterOne, unknownVersion, removedAll, afterAll)
	}
}

func TestAComponentWithNoUsableVersionIsNotListed(t *testing.T) {
	t.Parallel()
	s := versionedServer(false)
	s.Disable(fastmcp.Match{Names: []string{"t"}})

	if got := listed(t, connect(t, s)); slices.Contains(got, "tool t") || len(got) != 3 {
		t.Fatalf("listed %q", got)
	}
}

func TestAVersionedToolsErrorIsAToolError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("s", quiet())
	fastmcp.AddTool(s, "fail", func(context.Context, struct{}) (string, error) { return "", errors.New("disk full") }, fastmcp.Versioned("1"))

	res, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "fail", Arguments: map[string]any{}})

	text, _ := res.Content[0].(*mcp.TextContent)
	if err != nil || !res.IsError || text.Text != "Error calling tool 'fail': disk full" {
		t.Fatal(answer(res, err))
	}
}

func TestRemovingTheLastVersionRemovesTheTool(t *testing.T) {
	t.Parallel()
	s := versionedServer(false)

	removed := s.RemoveToolVersion("t", "1.0") && s.RemoveToolVersion("t", "2.0")

	if got := listed(t, connect(t, s)); !removed || slices.Contains(got, "tool t") {
		t.Fatalf("%v %q", removed, got)
	}
}

func TestAVersionedPromptChecksItsRequiredArguments(t *testing.T) {
	t.Parallel()
	_, err := connect(t, versionedServer(false)).GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "p"})

	if err == nil || !strings.Contains(err.Error(), `missing required argument "topic" for prompt "p"`) {
		t.Fatal(err)
	}
}

type idList struct {
	IDs []string `json:"id"`
}

func TestAVersionedTemplateDoesNotReadAURIItRefuses(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("s", quiet())
	fastmcp.AddResourceTemplate(s, "data://l/{id}", func(context.Context, idList) (string, error) { return "read", nil }, fastmcp.Versioned("1"))

	// The value decodes to a list holding "..", which the traversal
	// screen refuses.
	_, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: `data://l/%5B%22..%22%5D`})

	if err == nil || !strings.Contains(err.Error(), "Resource not found") {
		t.Fatal(err)
	}
}

func TestUpdatesOfAVersionedResourceReachOnlyCallersWhoMayReadIt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("subscribe", quiet(), withTestStateKey())
	fastmcp.AddResource(s, "data://public", helloResource)
	fastmcp.AddResource(s, "data://secret", helloResource, fastmcp.Versioned("1"), needsAdmin)
	sent := sentUpdates(s)
	subscribeAs(t, s, "read", "data://secret", "data://public")

	for _, uri := range []string{"data://secret", "data://public"} {
		if err := s.NotifyResourceUpdated(t.Context(), uri); err != nil {
			t.Fatal(err)
		}
	}

	if got := sent(); len(got) != 1 || got[0] != "data://public" {
		t.Fatalf("sent %q", got)
	}
}

// TestAListenerHearsNothingOfAVersionItMayNotUse adds or removes a
// disabled version of a tool whose other version the listener sees, then
// adds a prompt: the first change the client hears shows whether it heard
// of the version.
func TestAListenerHearsNothingOfAVersionItMayNotUse(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		act  func(*fastmcp.Server)
		want string
	}{
		"adding a disabled version":     {func(s *fastmcp.Server) { fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("2.0")) }, "prompts"},
		"removing a disabled version":   {func(s *fastmcp.Server) { s.RemoveToolVersion("t", "3.0") }, "prompts"},
		"adding a version it may use":   {func(s *fastmcp.Server) { fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1.5")) }, "tools"},
		"replacing the version it uses": {func(s *fastmcp.Server) { fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1.0")) }, "tools"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("listening", withTestStateKey(), quiet())
			fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("1.0"))
			fastmcp.AddTool(s, "t", hello, fastmcp.Versioned("3.0"))
			s.Disable(fastmcp.Match{Version: &fastmcp.VersionSpec{GTE: "2"}})
			sent := listChangesSent(s)
			heard := listenAs(t, s, "read")

			c.act(s)
			<-sent
			fastmcp.AddPrompt(s, "public", helloPrompt)
			<-sent

			if got := <-heard; got != c.want {
				t.Fatalf("heard %q first", got)
			}
		})
	}
}
