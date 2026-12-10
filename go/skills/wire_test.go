package skills_test

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func equalJSON(t *testing.T, got, want any) bool {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return string(g) == string(w)
}

// The expected URIs are what Python's quote(x, safe="/") produces.
func TestFileURIQuotesAsPython(t *testing.T) {
	t.Parallel()
	cases := map[[2]string]string{
		{"my skill", "a+b.md"}:           "skill://my%20skill/a%2Bb.md",
		{"review", "SKILL.md"}:           "skill://review/SKILL.md",
		{"a/b", "refs/x y.md"}:           "skill://a/b/refs/x%20y.md",
		{"review", "&=:@$,;!'()*~_.-"}:   "skill://review/%26%3D%3A%40%24%2C%3B%21%27%28%29%2A~_.-",
		{"review", "é#?%.md"}:            "skill://review/%C3%A9%23%3F%25.md",
		{"review", "AZaz09/\x00\x7f.md"}: "skill://review/AZaz09/%00%7F.md",
	}
	for in, want := range cases {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			if got := skills.FileURI(in[0], in[1]); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestResultsDecode(t *testing.T) {
	t.Parallel()
	var list skills.ListResult
	var get skills.GetResult

	listErr := json.Unmarshal([]byte(`{"ttlMs":5,"cacheScope":"public","skills":[],"nextCursor":"c","resultType":"complete"}`), &list)
	getErr := json.Unmarshal([]byte(`{"ttlMs":0,"cacheScope":"private","skill":{"uri":"u"},"resultType":"complete"}`), &get)

	if listErr != nil || getErr != nil || list.TTLMs != 5 || list.NextCursor != "c" || get.Skill.URI != "u" {
		t.Fatalf("got %+v %v, %+v %v", list, listErr, get, getErr)
	}
}

func TestWireShapes(t *testing.T) {
	t.Parallel()
	entry := skills.Entry{
		URI:         "skill://review/SKILL.md",
		Frontmatter: map[string]any{"name": "review"},
		Resources:   []skills.Resource{{URI: "skill://review/SKILL.md", Digest: "sha256:00", Size: 3}},
	}
	cases := map[string]struct {
		value any
		want  string
	}{
		"list params": {skills.ListParams{}, `{}`},
		"get params":  {skills.GetParams{URI: "skill://review/SKILL.md"}, `{"uri":"skill://review/SKILL.md"}`},
		"list result pointer": {
			&skills.ListResult{Cacheable: mcp.Cacheable{CacheScope: "public"}},
			`{"ttlMs":0,"cacheScope":"public","skills":[],"resultType":"complete"}`,
		},
		"list result": {
			skills.ListResult{Cacheable: mcp.Cacheable{TTLMs: 5, CacheScope: "public"}, Skills: []skills.Entry{entry}},
			`{"ttlMs":5,"cacheScope":"public","skills":[{"uri":"skill://review/SKILL.md","frontmatter":{"name":"review"},"resources":[{"uri":"skill://review/SKILL.md","digest":"sha256:00","size":3}]}],"resultType":"complete"}`,
		},
		"empty list result": {
			skills.ListResult{},
			`{"ttlMs":0,"cacheScope":"private","skills":[],"resultType":"complete"}`,
		},
		"directory params": {skills.ReadDirectoryParams{URI: "skill://review/refs", Cursor: "c"}, `{"uri":"skill://review/refs","cursor":"c"}`},
		"empty directory result": {
			skills.ReadDirectoryResult{},
			`{"ttlMs":0,"cacheScope":"private","resources":[],"resultType":"complete"}`,
		},
		"directory result": {
			&skills.ReadDirectoryResult{
				Cacheable:  mcp.Cacheable{TTLMs: 5, CacheScope: "public"},
				Resources:  []*mcp.Resource{{URI: "skill://review/refs", Name: "refs", MIMEType: skills.DirectoryMIMEType}},
				NextCursor: "c",
			},
			`{"ttlMs":5,"cacheScope":"public","resources":[{"mimeType":"inode/directory","name":"refs","uri":"skill://review/refs"}],"nextCursor":"c","resultType":"complete"}`,
		},
		"get result": {
			skills.GetResult{Skill: entry},
			`{"ttlMs":0,"cacheScope":"private","skill":{"uri":"skill://review/SKILL.md","frontmatter":{"name":"review"},"resources":[{"uri":"skill://review/SKILL.md","digest":"sha256:00","size":3}]},"resultType":"complete"}`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}
