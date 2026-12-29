package fastmcp

import (
	"log/slog"
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNewToolConfig(t *testing.T) {
	t.Parallel()
	in := &jsonschema.Schema{Type: "object"}
	out := &jsonschema.Schema{Type: "string"}
	notDestructive := false

	got := newToolConfig([]ToolOption{
		Description("Search notes."), Title("Search"),
		Tags("notes"), Tags("search"), Meta(map[string]any{"a": 1}), Meta(map[string]any{"b": 2}),
		ToolAnnotations(mcp.ToolAnnotations{DestructiveHint: &notDestructive}), ReadOnly(),
		InputSchema(in), OutputSchema(out), UI("ui://notes/chart"),
	})

	want := toolConfig{
		description:  "Search notes.",
		title:        "Search",
		tags:         []string{"notes", "search"},
		meta:         map[string]any{"a": 1, "b": 2},
		annotations:  &mcp.ToolAnnotations{DestructiveHint: &notDestructive, ReadOnlyHint: true},
		inputSchema:  in,
		outputSchema: out,
		ui:           "ui://notes/chart",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestReadOnlyAloneSetsTheHint(t *testing.T) {
	t.Parallel()
	got := newToolConfig([]ToolOption{ReadOnly()})

	if got.annotations == nil || !got.annotations.ReadOnlyHint {
		t.Fatalf("got %+v", got.annotations)
	}
}

func TestToolAnnotationsReplacesReadOnly(t *testing.T) {
	t.Parallel()
	got := newToolConfig([]ToolOption{ReadOnly(), ToolAnnotations(mcp.ToolAnnotations{Title: "t"})})

	if !reflect.DeepEqual(got.annotations, &mcp.ToolAnnotations{Title: "t"}) {
		t.Fatalf("got %+v", got.annotations)
	}
}

func TestNewResourceConfig(t *testing.T) {
	t.Parallel()
	got := newResourceConfig([]ResourceOption{
		Description("A note."), Title("Note"), Tags("notes"), Meta(map[string]any{"a": 1}),
		MIMEType("text/markdown"), ExemptParams("path"), ExemptParams("dir"),
	})

	want := resourceConfig{
		description: "A note.",
		title:       "Note",
		mimeType:    "text/markdown",
		tags:        []string{"notes"},
		meta:        map[string]any{"a": 1},
		exempt:      []string{"path", "dir"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestNewPromptConfig(t *testing.T) {
	t.Parallel()
	got := newPromptConfig([]PromptOption{
		Description("Start a review."), Title("Review"), Tags("review"), Meta(map[string]any{"a": 1}),
	})

	want := promptConfig{
		description: "Start a review.",
		title:       "Review",
		tags:        []string{"review"},
		meta:        map[string]any{"a": 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestToolWireMeta(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []ToolOption
		want mcp.Meta
	}{
		"nothing": {nil, mcp.Meta{"fastmcp": map[string]any{"tags": []string{}}}},
		"meta only": {
			[]ToolOption{Meta(map[string]any{"a": 1})},
			mcp.Meta{"a": 1, "fastmcp": map[string]any{"tags": []string{}}},
		},
		"tags sorted without duplicates": {
			[]ToolOption{Tags("b", "a", "b")},
			mcp.Meta{"fastmcp": map[string]any{"tags": []string{"a", "b"}}},
		},
		"SDK namespace with metadata tags": {
			[]ToolOption{Meta(mcp.Meta{"fastmcp": mcp.Meta{"owner": "ops", "tags": []string{"admin"}}})},
			mcp.Meta{"fastmcp": map[string]any{"owner": "ops", "tags": []string{"admin"}}},
		},
		"tags merged into fastmcp meta": {
			[]ToolOption{Meta(map[string]any{"fastmcp": map[string]any{"v": 1}}), Tags("a")},
			mcp.Meta{"fastmcp": map[string]any{"v": 1, "tags": []string{"a"}}},
		},
		"fastmcp meta that is not a map": {
			[]ToolOption{Meta(map[string]any{"fastmcp": "x"}), Tags("a")},
			mcp.Meta{"fastmcp": map[string]any{"tags": []string{"a"}}},
		},
		"ui": {
			[]ToolOption{UI("ui://chart")},
			mcp.Meta{"fastmcp": map[string]any{"tags": []string{}}, "ui": map[string]any{"resourceUri": "ui://chart"}},
		},
		"ui merged into ui meta": {
			[]ToolOption{Meta(map[string]any{"ui": map[string]any{"prefersBorder": true}}), UI("ui://chart")},
			mcp.Meta{"fastmcp": map[string]any{"tags": []string{}}, "ui": map[string]any{"prefersBorder": true, "resourceUri": "ui://chart"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := newToolConfig(tc.opts).wireMeta(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v", got)
			}
		})
	}
}

func TestResourceAndPromptWireMeta(t *testing.T) {
	t.Parallel()
	want := mcp.Meta{"a": 1, "fastmcp": map[string]any{"tags": []string{"x"}}}
	resource := newResourceConfig([]ResourceOption{Meta(map[string]any{"a": 1}), Tags("x")}).wireMeta()
	prompt := newPromptConfig([]PromptOption{Meta(map[string]any{"a": 1}), Tags("x")}).wireMeta()

	if !reflect.DeepEqual(resource, want) || !reflect.DeepEqual(prompt, want) {
		t.Fatalf("resource %#v, prompt %#v", resource, prompt)
	}
}

func TestWireMetaLeavesTheOptionMapAlone(t *testing.T) {
	t.Parallel()
	c := newToolConfig([]ToolOption{Meta(map[string]any{"a": 1}), Tags("x"), UI("ui://chart")})

	c.wireMeta()

	if !reflect.DeepEqual(c.meta, map[string]any{"a": 1}) {
		t.Fatalf("meta became %#v", c.meta)
	}
}

func TestServerDefaults(t *testing.T) {
	t.Parallel()
	s := New("s")

	if s.logger() != slog.Default() || s.cfg.stateTTL.Minutes() != 10 || s.cfg.version != Version() {
		t.Fatalf("got %+v", s.cfg)
	}
}

func TestGetenvUsesTheEnvOption(t *testing.T) {
	t.Parallel()
	env := map[string]string{"FASTMCP_PORT": "8123"}
	s := New("s", WithEnv(func(key string) string { return env[key] }))

	if got := s.getenv("FASTMCP_PORT"); got != "8123" {
		t.Fatalf("got %q", got)
	}
}
