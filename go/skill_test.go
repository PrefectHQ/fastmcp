package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

func newSkill(t *testing.T, name string, files map[string][]byte) *skills.Skill {
	t.Helper()
	s, err := skills.New(name, "The "+name+" skill.", "# "+name+"\n", files)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// mixedSkill has a file of each kind that is sent differently.
func mixedSkill(t *testing.T) *skills.Skill {
	t.Helper()
	return newSkill(t, "mixed", map[string][]byte{
		"notes.txt":  []byte("plain"),
		"latin1.txt": {'c', 'a', 'f', 0xe9},
		"logo.png":   {0x89, 'P', 'N', 'G'},
		"data.zzqx":  []byte("unknown"),
	})
}

func TestAddSkillAdvertisesTheExtension(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(mixedSkill(t))

	got := connect(t, s).InitializeResult().Capabilities.Extensions

	if _, ok := got[skills.ExtensionID]; !ok {
		t.Fatalf("extensions %v", got)
	}
}

func TestSkillFilesAreResources(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(mixedSkill(t))
	cs := connect(t, s)
	cases := map[string]struct {
		mimeType string
		blob     bool
	}{
		"SKILL.md":   {"text/markdown", false},
		"notes.txt":  {"text/plain", false},
		"latin1.txt": {"text/plain", true},
		"logo.png":   {"image/png", true},
		"data.zzqx":  {"application/octet-stream", true},
		"_manifest":  {"application/json", false},
	}
	for file, tc := range cases {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			uri := skills.FileURI("mixed", file)

			res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
			if err != nil {
				t.Fatal(err)
			}

			got := res.Contents[0]
			if got.URI != uri || got.MIMEType != tc.mimeType || (got.Blob != nil) != tc.blob {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestSkillResourcesAreListed(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(mixedSkill(t))

	list, err := connect(t, s).ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]*mcp.Resource{}
	for _, r := range list.Resources {
		got[r.Name] = r
	}
	skillMD, manifest := got["mixed/SKILL.md"], got["mixed/_manifest"]
	if len(got) != 6 || skillMD == nil || manifest == nil {
		t.Fatalf("got %v", list.Resources)
	}
	if skillMD.Description != "The mixed skill." || manifest.Description != "File listing for mixed" ||
		got["mixed/notes.txt"].Description != "" {
		t.Fatalf("SKILL.md %+v, _manifest %+v", skillMD, manifest)
	}
}

func TestManifestResourceMatchesPython(t *testing.T) {
	t.Parallel()
	skill := mixedSkill(t)
	s := fastmcp.New("skills")
	s.AddSkill(skill)

	got := readContents(t, s, "skill://mixed/_manifest")

	var manifest struct {
		Skill string           `json:"skill"`
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal([]byte(got.Text), &manifest); err != nil {
		t.Fatal(err)
	}
	if got.Text != string(skill.Manifest()) || manifest.Skill != "mixed" || len(manifest.Files) != 5 {
		t.Fatalf("got %s", got.Text)
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range manifest.Files[0] {
			yield(k)
		}
	})
	if !slices.Equal(keys, []string{"hash", "path", "size"}) {
		t.Fatalf("file keys %v", keys)
	}
}

func TestSkillsListIsInURIOrder(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "zeta", nil))
	s.AddSkill(newSkill(t, "alpha", nil))

	got, err := fastmcptest.Connect(t, s).ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 || got[0].URI != "skill://alpha/SKILL.md" || got[1].URI != "skill://zeta/SKILL.md" {
		t.Fatalf("got %v", got)
	}
}

// rawSkillsPage sends skills/list with cursor through a raw SDK client, so
// the test sees the cursor and cache fields that client.ListSkills drops.
func rawSkillsPage(t *testing.T, s *fastmcp.Server, cursor string) (*skills.ListResult, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*skills.ListParams, *skills.ListResult](c, "skills/list"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return mcp.CallCustomMethod[*skills.ListParams, *skills.ListResult](t.Context(), cs, "skills/list", &skills.ListParams{Cursor: cursor})
}

func rawSkillsList(t *testing.T, s *fastmcp.Server) *skills.ListResult {
	t.Helper()
	res, err := rawSkillsPage(t, s, "")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// pageURIs renders a skills/list page as its URIs and whether it has a
// next cursor.
func pageURIs(res *skills.ListResult) string {
	uris := make([]string, 0, len(res.Skills))
	for _, e := range res.Skills {
		uris = append(uris, e.URI)
	}
	return fmt.Sprintf("%v more=%t", uris, res.NextCursor != "")
}

func TestSkillsListPagesByPageSize(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", fastmcp.WithPageSize(2))
	for _, name := range []string{"charlie", "alpha", "bravo"} {
		s.AddSkill(newSkill(t, name, nil))
	}

	first := rawSkillsList(t, s)
	second, err := rawSkillsPage(t, s, first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}

	got := pageURIs(first) + " " + pageURIs(second)
	want := "[skill://alpha/SKILL.md skill://bravo/SKILL.md] more=true [skill://charlie/SKILL.md] more=false"
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestSkillsListPageThatFillsUpHasNoCursor(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", fastmcp.WithPageSize(2))
	s.AddSkill(newSkill(t, "alpha", nil))
	s.AddSkill(newSkill(t, "bravo", nil))

	if got, want := pageURIs(rawSkillsList(t, s)), "[skill://alpha/SKILL.md skill://bravo/SKILL.md] more=false"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestSkillsListRefusesAnInvalidCursor(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "alpha", nil))

	_, err := rawSkillsPage(t, s, "not a cursor!")

	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}

func TestSkillsResultsCarryCacheFields(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []fastmcp.ServerOption
		want mcp.Cacheable
	}{
		"default":   {nil, mcp.Cacheable{CacheScope: "public"}},
		"WithCache": {[]fastmcp.ServerOption{fastmcp.WithCache(time.Minute, "private")}, mcp.Cacheable{TTLMs: 60000, CacheScope: "private"}},
		"no scope":  {[]fastmcp.ServerOption{fastmcp.WithCache(time.Second, "")}, mcp.Cacheable{TTLMs: 1000, CacheScope: "public"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("skills", tc.opts...)
			s.AddSkill(newSkill(t, "cached", nil))

			if got := rawSkillsList(t, s).Cacheable; got != tc.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestAddSkillAfterServingPanics(t *testing.T) {
	t.Parallel()
	starts := map[string]func(*fastmcp.Server){
		"Handler":  func(s *fastmcp.Server) { _ = s.Handler() },
		"InMemory": func(s *fastmcp.Server) { _ = s.InMemory() },
		"MCP":      func(s *fastmcp.Server) { _ = s.MCP() },
	}
	for name, start := range starts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("skills", withTestStateKey())
			start(s)

			got := recoverPanic(func() { s.AddSkill(newSkill(t, "late", nil)) })

			if got != "fastmcp: AddSkill after the server started serving" {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func recoverPanic(f func()) (got any) {
	defer func() { got = recover() }()
	f()
	return nil
}

func TestDuplicateSkillReplacesTheFirstAndWarns(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("skills", logs.logger())
	s.AddSkill(newSkill(t, "dup", map[string][]byte{"old.md": []byte("old")}))
	replacement := newSkill(t, "dup", map[string][]byte{"new.md": []byte("new")})
	s.AddSkill(replacement)
	c := fastmcptest.Connect(t, s)

	list, err := c.ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	resources, err := c.ListResources(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(list) != 1 || list[0].Resources[1].URI != "skill://dup/new.md" || len(resources) != 3 {
		t.Fatalf("skills %v, resources %v", list, resources)
	}
	_, err = c.ReadResource(t.Context(), "skill://dup/old.md")
	if err == nil {
		t.Fatal("the replaced skill's file is still served")
	}
	if w := logs.replaced(); !slices.Equal(w, []string{"skill dup"}) {
		t.Fatalf("warnings %q", w)
	}
}

func TestResourceAtASkillFileURIWarns(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("skills", logs.logger())
	s.AddSkill(newSkill(t, "notes", nil))

	fastmcp.AddResource(s, "skill://notes/SKILL.md", returns("replaced", nil))

	if w := logs.replaced(); !slices.Equal(w, []string{"resource skill://notes/SKILL.md"}) {
		t.Fatalf("warnings %q", w)
	}
}

// impostorSkills is a user extension that takes the skills identifier.
type impostorSkills struct{ fastmcp.BaseExtension }

func (impostorSkills) Identifier() string { return skills.ExtensionID }

func TestAddSkillPanicsWhenAnotherExtensionHasTheSkillsIdentifier(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("taken", fastmcp.WithExtension(impostorSkills{}))

	got := panicMessage(func() { s.AddSkill(newSkill(t, "alpha", nil)) })

	if !strings.Contains(got, "another extension") {
		t.Fatalf("got %q", got)
	}
}

func TestSkillsMethodConflictLeavesTheServerUsable(t *testing.T) {
	t.Parallel()
	get := fastmcp.CustomMethod("skills/get", func(_ context.Context, p *skills.GetParams) (*skills.GetResult, error) {
		return &skills.GetResult{Skill: skills.Entry{URI: p.URI}}, nil
	})
	owner := recordingExtension{id: "com.example/catalog", methods: []fastmcp.Method{get}}
	skill := newSkill(t, "alpha", nil)
	child := skillsServer(t, "alpha")
	cases := map[string]func(*fastmcp.Server){
		"AddSkill": func(s *fastmcp.Server) { s.AddSkill(skill) },
		"AddSkillsProvider": func(s *fastmcp.Server) {
			s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
				return nil, nil
			}))
		},
		"Mount": func(s *fastmcp.Server) { s.Mount(child) },
	}
	for name, register := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("skills", fastmcp.WithExtension(owner))

			msg := panicMessage(func() { register(s) })

			if !strings.Contains(msg, `serves method "skills/get"`) {
				t.Fatalf("panic %q", msg)
			}
			got, err := rawSkillGet(t, s, "skill://alpha/SKILL.md")
			if err != nil || got.Skill.URI != "skill://alpha/SKILL.md" {
				t.Fatalf("original skills/get returned %v, %v", got, err)
			}
			_, err = rawSkillsPage(t, s, "")
			if rpc, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpc.Code != jsonrpc.CodeMethodNotFound {
				t.Fatalf("skills/list returned %v, want method not found", err)
			}
		})
	}
}

func TestDuplicateSkillFollowsOnDuplicate(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		behavior fastmcp.DuplicateBehavior
		want     string
	}{
		"replace": {fastmcp.DuplicateReplace, "new"},
		"ignore":  {fastmcp.DuplicateIgnore, "old"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("skills", fastmcp.WithOnDuplicate(c.behavior))
			s.AddSkill(newSkill(t, "dup", map[string][]byte{"notes.md": []byte("old")}))
			s.AddSkill(newSkill(t, "dup", map[string][]byte{"notes.md": []byte("new")}))

			got := readContents(t, s, "skill://dup/notes.md")

			if got.Text != c.want {
				t.Fatalf("text %q, want %q", got.Text, c.want)
			}
		})
	}
}

func TestDuplicateSkillFileKeepsTheResourceWhenIgnored(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", fastmcp.WithOnDuplicate(fastmcp.DuplicateIgnore))
	fastmcp.AddResource(s, "skill://notes/SKILL.md", returns("resource", nil))
	s.AddSkill(newSkill(t, "notes", nil))

	got := readContents(t, s, "skill://notes/SKILL.md")
	manifest := readContents(t, s, "skill://notes/_manifest")

	if got.Text != "resource" || manifest.Text == "" {
		t.Fatalf("SKILL.md %q, manifest %q", got.Text, manifest.Text)
	}
}

func TestDuplicateSkillPanicsBeforeChangingAnythingOnError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", fastmcp.WithOnDuplicate(fastmcp.DuplicateError))
	fastmcp.AddResource(s, "skill://notes/SKILL.md", returns("resource", nil))

	msg := panicMessage(func() { s.AddSkill(newSkill(t, "notes", nil)) })
	resources, err := connect(t, s).ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(msg, "already registered") || len(resources.Resources) != 1 {
		t.Fatalf("panic %q, resources %v", msg, resources.Resources)
	}
}
