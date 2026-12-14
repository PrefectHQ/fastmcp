package fastmcp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type noteParams struct {
	ID string `json:"id"`
}

func readNoteID(_ context.Context, p noteParams) (string, error) { return "note " + p.ID, nil }

type fileParams struct {
	Path string `json:"path"`
}

func readFilePath(_ context.Context, p fileParams) (string, error) { return "file " + p.Path, nil }

// templateServer has one template of each kind: {id} and {path*}.
func templateServer(opts ...fastmcp.ResourceOption) *fastmcp.Server {
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "note://{id}", readNoteID, opts...)
	fastmcp.AddResourceTemplate(s, "files://{path*}", readFilePath)
	return s
}

func TestTemplateReadsDecodedValues(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ uri, want string }{
		"one segment":                 {"note://7", "note 7"},
		"escaped slash in {id}":       {"note://a%2Fb", "note a/b"},
		"dots inside a segment":       {"note://v1..v2", "note v1..v2"},
		"query is ignored":            {"files://a/b?x=1", "file a/b"},
		"fragment is ignored":         {"files://a/b#top", "file a/b"},
		"query is ignored in {id}":    {"note://a?x=1", "note a"},
		"fragment is ignored in {id}": {"note://a#top", "note a"},
		"non-ASCII in {id}":           {"note://café", "note café"},
		"non-ASCII in {path*}":        {"files://a/café", "file a/café"},
		"space in {path*}":            {"files://a b", "file a b"},
		"wildcard spans segments":     {"files://a/b/c.txt", "file a/b/c.txt"},
		"wildcard climbs back":        {"files://a/../b", "file a/../b"},
		"escaped percent":             {"note://100%25", "note 100%"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := readContents(t, templateServer(), tc.uri)

			if got.Text != tc.want || got.URI != tc.uri {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestTemplateRefusesTraversal(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"dot dot in {id}":             "note://..",
		"escaped dot dot in {id}":     "note://%2E%2E",
		"leading slash in {id}":       "note://%2Fetc",
		"drive in {id}":               "note://C%3A%5Cx",
		"NUL in {id}":                 "note://a%00",
		"dot dot in {path*}":          "files://a/../../b",
		"backslash dot dot":           "files://a%5C..%5C..%5Cb",
		"leading slash in {path*}":    "files:///etc/passwd",
		"leading backslash":           "files://%5Cserver",
		"drive in {path*}":            "files://C:%5Cx",
		"empty value":                 "note://",
		"wildcard with no characters": "files://",
	}
	for name, uri := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := readError(t, templateServer(), uri)

			if got.Code != jsonrpc.CodeInvalidParams || got.Message != "Resource not found: '"+uri+"'" {
				t.Fatalf("got %d %q", got.Code, got.Message)
			}
		})
	}
}

func TestExemptParamsLetsTraversalThrough(t *testing.T) {
	t.Parallel()

	got := readContents(t, templateServer(fastmcp.ExemptParams("id")), "note://..")

	if got.Text != "note .." {
		t.Fatalf("got %+v", got)
	}
}

func TestTemplateIsListedAsAuthored(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "files://{root}/{path*}", func(_ context.Context, p struct {
		Root string `json:"root"`
		Path string `json:"path"`
	},
	) (string, error) {
		return p.Root + p.Path, nil
	}, fastmcp.Title("Files"), fastmcp.Description("Any file"), fastmcp.Tags("fs"))
	fastmcp.AddResourceTemplate(s, "note://{id}", readNoteID, fastmcp.MIMEType("text/markdown"))

	res, err := connect(t, s).ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]*mcp.ResourceTemplate{}
	for _, rt := range res.ResourceTemplates {
		got[rt.URITemplate] = rt
	}
	files, note := got["files://{root}/{path*}"], got["note://{id}"]
	if files == nil || note == nil {
		t.Fatalf("got %v", res.ResourceTemplates)
	}
	if files.Name != "files://{root}/{path*}" || files.Title != "Files" || files.Description != "Any file" ||
		files.MIMEType != "text/plain" || files.Meta["fastmcp"] == nil || note.MIMEType != "text/markdown" {
		t.Fatalf("got %+v and %+v", files, note)
	}
}

func TestTemplateDecodesTypedValues(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "page://{n}", func(_ context.Context, p struct {
		N int `json:"n"`
	},
	) (int, error) {
		return p.N * 2, nil
	})

	got := readContents(t, s, "page://21")

	if got.Text != "42" {
		t.Fatalf("got %+v", got)
	}
}

func TestTemplateValueThatDoesNotDecodeIsInvalidParams(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "page://{n}", func(_ context.Context, p struct {
		N int `json:"n"`
	},
	) (int, error) {
		return p.N, nil
	})

	got := readError(t, s, "page://seven")

	if got.Code != jsonrpc.CodeInvalidParams || got.Message != `invalid arguments: "n" must be an integer, not "seven"` {
		t.Fatalf("got %d %q", got.Code, got.Message)
	}
}

func TestTemplateWithLiteralQueryMatchesIt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "search://items?q={id}#{path}", func(_ context.Context, p struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	},
	) (string, error) {
		return p.ID + " " + p.Path, nil
	})

	got := readContents(t, s, "search://items?q=go#top")

	if got.Text != "go top" {
		t.Fatalf("got %+v", got)
	}
}

func TestBadTemplatePanics(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		template string
		opts     []fastmcp.ResourceOption
		want     string
	}{
		"reserved expansion": {"files://{+id}", nil, "{+id} is not supported"},
		"query expansion":    {"note://x{?id}", nil, "{?id} is not supported"},
		"two variables":      {"note://{id,x}", nil, "{id,x} is not supported"},
		"prefix modifier":    {"note://{id:3}", nil, "{id:3} is not supported"},
		"open brace":         {"note://{{id}", nil, "unbalanced brace"},
		"close brace":        {"note://{id}}", nil, "unbalanced brace"},
		"repeated variable":  {"note://{id}/{id}", nil, `variable "id" appears twice`},
		"variable no field":  {"note://{id}/{x}", nil, `variable "x" has no field`},
		"field no variable":  {"note://x", nil, `field "id" has no variable`},
		"unknown exemption":  {"note://{id}", []fastmcp.ResourceOption{fastmcp.ExemptParams("x")}, `ExemptParams names "x"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := panicText(func() {
				fastmcp.AddResourceTemplate(fastmcp.New("t"), tc.template, readNoteID, tc.opts...)
			})

			if !strings.Contains(got, tc.want) {
				t.Fatalf("panic %q does not contain %q", got, tc.want)
			}
		})
	}
}

func TestTemplateWithNonStructParamsPanics(t *testing.T) {
	t.Parallel()

	got := panicText(func() {
		fastmcp.AddResourceTemplate(fastmcp.New("t"), "note://{id}",
			func(context.Context, string) (string, error) { return "", nil })
	})

	if !strings.Contains(got, "is not a struct") {
		t.Fatalf("got %q", got)
	}
}

// panicText runs f and returns what it panicked with, or "" when it did
// not panic.
func panicText(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg, _ = r.(string)
		}
	}()
	f()
	return ""
}
