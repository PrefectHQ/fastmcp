package fastmcp_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// skillTree writes files, keyed by slash-separated path, below a new
// directory and returns the directory.
func skillTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func skillMD(name string) string {
	return "---\nname: " + name + "\ndescription: The " + name + " skill.\n---\n# " + name + "\n"
}

// opsTree has a skill at the root of the tree and one two folders down.
func opsTree(t *testing.T) string {
	t.Helper()
	return skillTree(t, map[string]string{
		"review/SKILL.md":           skillMD("review"),
		"review/refs/checklist.md":  "- tests\n",
		"ops/deploy/SKILL.md":       skillMD("deploy"),
		"ops/deploy/scripts/run.md": "run\n",
	})
}

func directoryServer(t *testing.T, root string, opts ...fastmcp.SkillsDirectoryOption) *fastmcp.Server {
	t.Helper()
	p, err := fastmcp.NewSkillsDirectoryProvider([]string{root}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("skills")
	s.AddSkillsProvider(p)
	return s
}

func listedURIs(t *testing.T, s *fastmcp.Server) []string {
	t.Helper()
	entries, err := fastmcptest.Connect(t, s).ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var uris []string
	for _, e := range entries {
		uris = append(uris, e.URI)
	}
	return uris
}

func TestSkillsDirectoryProviderListsSkillsAtTheirPaths(t *testing.T) {
	t.Parallel()

	got := listedURIs(t, directoryServer(t, opsTree(t)))

	if want := []string{"skill://ops/deploy/SKILL.md", "skill://review/SKILL.md"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSkillsDirectoryProviderServesReadAndGet(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, directoryServer(t, opsTree(t)))

	skill, err := c.ReadSkill(t.Context(), "skill://ops/deploy/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	got := slices.Sorted(maps.Keys(maps.Collect(skill.Files())))
	if want := []string{"SKILL.md", "scripts/run.md"}; !slices.Equal(got, want) || skill.Name() != "deploy" {
		t.Fatalf("got %q for %q", got, skill.Name())
	}
}

func TestSkillsDirectoryProviderServesFilesAsResources(t *testing.T) {
	t.Parallel()
	s := directoryServer(t, opsTree(t))
	c := fastmcptest.Connect(t, s)

	listed, err := c.ListResources(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	manifest := readContents(t, s, "skill://ops/deploy/_manifest")
	run := readContents(t, s, "skill://ops/deploy/scripts/run.md")

	names := make([]string, 0, len(listed))
	for _, r := range listed {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	want := []string{
		"ops/deploy/SKILL.md", "ops/deploy/_manifest", "ops/deploy/scripts/run.md",
		"review/SKILL.md", "review/_manifest", "review/refs/checklist.md",
	}
	if !slices.Equal(names, want) || run.Text != "run\n" || run.MIMEType != "text/markdown" ||
		!strings.Contains(manifest.Text, `"skill": "deploy"`) || manifest.MIMEType != "application/json" {
		t.Fatalf("listed %q, run %+v, manifest %+v", names, run, manifest)
	}
}

func TestSkillsProviderReadsOfMissingFilesAreNotFound(t *testing.T) {
	t.Parallel()
	s := directoryServer(t, opsTree(t))

	for _, uri := range []string{"skill://review/missing.md", "skill://nobody/SKILL.md", "file:///review/SKILL.md"} {
		if got := readError(t, s, uri); got.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("%s: got %v", uri, got)
		}
	}
}

func TestSkillsExtensionDeclaresDirectoryRead(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "review", nil))

	got := connect(t, s).InitializeResult().Capabilities.Extensions[skills.ExtensionID]

	if settings, _ := got.(map[string]any); settings["directoryRead"] != true {
		t.Fatalf("got %v", got)
	}
}

// rawDirectoryPage sends resources/directory/read through a raw SDK
// client, so the test sees the cursor and cache fields.
func rawDirectoryPage(t *testing.T, s *fastmcp.Server, uri, cursor string) (*skills.ReadDirectoryResult, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*skills.ReadDirectoryParams, *skills.ReadDirectoryResult](c, "resources/directory/read"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return mcp.CallCustomMethod[*skills.ReadDirectoryParams, *skills.ReadDirectoryResult](t.Context(), cs, "resources/directory/read",
		&skills.ReadDirectoryParams{URI: uri, Cursor: cursor})
}

func childNames(res *skills.ReadDirectoryResult) []string {
	var names []string
	for _, r := range res.Resources {
		names = append(names, r.Name+" "+r.MIMEType)
	}
	return names
}

func TestDirectoryReadListsChildrenOfAddedAndProvidedSkills(t *testing.T) {
	t.Parallel()
	s := directoryServer(t, opsTree(t))
	s.AddSkill(newSkill(t, "added", map[string][]byte{"refs/one.md": []byte("1")}))
	cases := map[string][]string{
		"skill://added":      {"SKILL.md text/markdown", "_manifest application/json", "refs inode/directory"},
		"skill://added/refs": {"one.md text/markdown"},
		"skill://ops":        {"deploy inode/directory"},
		"skill://review":     {"SKILL.md text/markdown", "_manifest application/json", "refs inode/directory"},
	}
	for uri, want := range cases {
		t.Run(uri, func(t *testing.T) {
			t.Parallel()
			res, err := rawDirectoryPage(t, s, uri, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := childNames(res); !slices.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestDirectoryReadResultCarriesCacheFields(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "review", nil))

	res, err := rawDirectoryPage(t, s, "skill://review", "")
	if err != nil {
		t.Fatal(err)
	}

	if res.CacheScope != "public" {
		t.Fatalf("got %+v", res.Cacheable)
	}
}

func TestDirectoryReadPagesByPageSize(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", fastmcp.WithPageSize(2))
	s.AddSkill(newSkill(t, "review", map[string][]byte{"a.md": nil, "b.md": nil}))

	first, err := rawDirectoryPage(t, s, "skill://review", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := rawDirectoryPage(t, s, "skill://review", first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}

	got := slices.Concat(childNames(first), []string{"|"}, childNames(second))
	want := []string{"SKILL.md text/markdown", "_manifest application/json", "|", "a.md text/markdown", "b.md text/markdown"}
	if !slices.Equal(got, want) || second.NextCursor != "" {
		t.Fatalf("got %q more=%q", got, second.NextCursor)
	}
}

func TestDirectoryReadErrorsAreInvalidParams(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "review", map[string][]byte{"refs/one.md": nil}))
	cases := map[string][2]string{
		"a file":         {"skill://review/refs/one.md", ""},
		"unknown":        {"skill://nobody", ""},
		"trailing slash": {"skill://review/", ""},
		"bad cursor":     {"skill://review", "not a cursor!"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := rawDirectoryPage(t, s, tc[0], tc[1])

			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestEarlierSkillsWinAPath(t *testing.T) {
	t.Parallel()
	s := directoryServer(t, skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")}))
	s.AddSkill(newSkill(t, "review", map[string][]byte{"own.md": []byte("own")}))

	skill, err := fastmcptest.Connect(t, s).ReadSkill(t.Context(), "skill://review/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := skill.File("own.md"); !ok {
		t.Fatal("the skill from AddSkill lost to the provider's")
	}
}

func TestSkillsDirectoryProviderReloadsOnRequest(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")})
	s := directoryServer(t, root, fastmcp.SkillsReloadOnRequest())
	before := listedURIs(t, s)

	writeFile(t, filepath.Join(root, "later", "SKILL.md"), skillMD("later"))
	after := listedURIs(t, s)

	if len(before) != 1 || len(after) != 2 {
		t.Fatalf("before %q, after %q", before, after)
	}
}

func TestSkillsDirectoryProviderKeepsTheLastValidSkillsWhenAReloadFails(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")})
	s := directoryServer(t, root, fastmcp.SkillsReloadOnRequest())

	writeFile(t, filepath.Join(root, "broken", "SKILL.md"), "not a skill")

	if got := listedURIs(t, s); !slices.Equal(got, []string{"skill://review/SKILL.md"}) {
		t.Fatalf("got %q", got)
	}
}

func TestSkillsDirectoryProviderReloadFollowsTheFolders(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")})
	p, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("skills")
	s.AddSkillsProvider(p)
	writeFile(t, filepath.Join(root, "later", "SKILL.md"), skillMD("later"))
	unchanged := listedURIs(t, s)

	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}

	if reloaded := listedURIs(t, s); len(unchanged) != 1 || len(reloaded) != 2 {
		t.Fatalf("unchanged %q, reloaded %q", unchanged, reloaded)
	}
}

func TestSkillsDirectoryProviderReloadKeepsTheLastValidSkillsOnError(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")})
	p, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "broken", "SKILL.md"), "not a skill")

	err = p.Reload()

	kept, skillsErr := p.Skills(t.Context())
	if err == nil || skillsErr != nil || len(kept) != 1 {
		t.Fatalf("reload %v, skills %v %v", err, kept, skillsErr)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNewSkillsDirectoryProviderFailsOnAnInvalidFolder(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"broken/SKILL.md": "not a skill"})

	_, err := fastmcp.NewSkillsDirectoryProvider([]string{root})

	if err == nil || !strings.Contains(err.Error(), "1 skill folder(s) are not valid Agent Skills") {
		t.Fatalf("got %v", err)
	}
}

func TestNewSkillsDirectoryProviderExpandsHome(t *testing.T) {
	home := skillTree(t, map[string]string{"skills/review/SKILL.md": skillMD("review")})
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	p, err := fastmcp.NewSkillsDirectoryProvider([]string{"~/skills"})
	if err != nil {
		t.Fatal(err)
	}

	if got, _ := p.Skills(t.Context()); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestVendorProvidersServeTheirAssistantsSkills(t *testing.T) {
	providers := map[string]struct {
		dir  string
		make func(...fastmcp.SkillsDirectoryOption) (*fastmcp.SkillsDirectoryProvider, error)
	}{
		"claude":   {".claude/skills", fastmcp.ClaudeSkillsProvider},
		"cursor":   {".cursor/skills", fastmcp.CursorSkillsProvider},
		"vscode":   {".copilot/skills", fastmcp.VSCodeSkillsProvider},
		"copilot":  {".copilot/skills", fastmcp.CopilotSkillsProvider},
		"codex":    {".codex/skills", fastmcp.CodexSkillsProvider},
		"gemini":   {".gemini/skills", fastmcp.GeminiSkillsProvider},
		"goose":    {".config/agents/skills", fastmcp.GooseSkillsProvider},
		"opencode": {".config/opencode/skills", fastmcp.OpenCodeSkillsProvider},
	}
	for name, tc := range providers {
		t.Run(name, func(t *testing.T) {
			home := skillTree(t, map[string]string{tc.dir + "/review/SKILL.md": skillMD("review")})
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)

			p, err := tc.make()
			if err != nil {
				t.Fatal(err)
			}

			if got, _ := p.Skills(t.Context()); !slices.Equal(slices.Sorted(maps.Keys(got)), []string{"review"}) {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestSkillCatalogProviderServesWhatItsLoaderReturns(t *testing.T) {
	t.Parallel()
	deploy := newSkill(t, "deploy", map[string][]byte{"run.md": []byte("run")})
	p := fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return map[string]*skills.Skill{"ops/deploy": deploy}, nil
	})
	s := fastmcp.New("skills")
	s.AddSkillsProvider(p)

	if got := listedURIs(t, s); !slices.Equal(got, []string{"skill://ops/deploy/SKILL.md"}) {
		t.Fatalf("got %q", got)
	}
}

func TestSkillVisibilityListsTheProvidersResourcesOncePerCatalog(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	skill := mixedSkill(t)
	var loads atomic.Int32
	s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		loads.Add(1)
		return map[string]*skills.Skill{"mixed": skill}, nil
	}))
	s.AddTransform(fastmcp.BaseTransform{})
	s.Disable(fastmcp.Match{Names: []string{"skill://other/SKILL.md"}})

	cl := fastmcptest.Connect(t, s)
	loads.Store(0)
	entries, err := cl.ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("skills = %v, want mixed", entries)
	}
	// Once for the skill catalog and once for its resource definitions,
	// regardless of how many files a skill contains.
	if n := loads.Load(); n > 2 {
		t.Errorf("loaded catalog %d times, want at most twice", n)
	}
}

func TestSkillCatalogProviderFailuresLeaveItsSkillsOut(t *testing.T) {
	t.Parallel()
	good := newSkill(t, "good", nil)
	cases := map[string]fastmcp.SkillLoader{
		"loader fails": func(context.Context) (map[string]*skills.Skill, error) { return nil, errors.New("down") },
		"invalid catalog": func(context.Context) (map[string]*skills.Skill, error) {
			return map[string]*skills.Skill{"wrong": good}, nil
		},
	}
	for name, load := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := newLogRecorder()
			s := fastmcp.New("skills", logs.logger())
			s.AddSkill(newSkill(t, "own", nil))
			s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(load))

			got := listedURIs(t, s)

			if !slices.Equal(got, []string{"skill://own/SKILL.md"}) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestSkillCatalogProviderFailuresFailItsResources(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return nil, errors.New("down")
	})

	_, listErr := p.ListResources(t.Context())
	_, _, readErr := p.ReadResource(t.Context(), &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "skill://a/SKILL.md"}})

	if listErr == nil || readErr == nil {
		t.Fatalf("list %v, read %v", listErr, readErr)
	}
}

type plainProvider struct{ fastmcp.BaseProvider }

func TestSkillsFromProvidersThatAreNotSkillSourcesAreIgnored(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "own", nil))
	s.AddProvider(plainProvider{})

	if got := listedURIs(t, s); !slices.Equal(got, []string{"skill://own/SKILL.md"}) {
		t.Fatalf("got %q", got)
	}
}

func TestAddSkillsProviderPanics(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) { return nil, nil })
	cases := map[string]struct {
		server *fastmcp.Server
		want   string
	}{
		"serving": {func() *fastmcp.Server {
			s := fastmcp.New("skills", withTestStateKey())
			_ = s.InMemory()
			return s
		}(), "fastmcp: AddSkillsProvider after the server started serving"},
		"taken": {fastmcp.New("taken", fastmcp.WithExtension(impostorSkills{})), "another extension"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := panicMessage(func() { tc.server.AddSkillsProvider(p) })
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// shadowServer serves review through AddSkill, and a second review with an
// extra file through a provider, so the provider's skill is shadowed.
func shadowServer(t *testing.T, logs ...fastmcp.ServerOption) *fastmcp.Server {
	t.Helper()
	s := fastmcp.New("skills", logs...)
	s.AddSkill(newSkill(t, "review", nil))
	s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return map[string]*skills.Skill{"review": newSkill(t, "review", map[string][]byte{"extra.md": []byte("shadowed")})}, nil
	}))
	return s
}

func catalogProviderOf(t *testing.T, files map[string][]byte) fastmcp.SkillsProvider {
	t.Helper()
	return fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return map[string]*skills.Skill{"review": newSkill(t, "review", files)}, nil
	})
}

func TestShadowedSkillsFilesAreNotReadable(t *testing.T) {
	t.Parallel()
	twoProviders := fastmcp.New("skills")
	twoProviders.AddSkillsProvider(catalogProviderOf(t, nil))
	twoProviders.AddSkillsProvider(catalogProviderOf(t, map[string][]byte{"extra.md": []byte("shadowed")}))
	servers := map[string]*fastmcp.Server{"skill then provider": shadowServer(t), "two providers": twoProviders}
	for name, s := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := readError(t, s, "skill://review/extra.md"); got.Code != jsonrpc.CodeInvalidParams {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestShadowedSkillsFilesAreNotListed(t *testing.T) {
	t.Parallel()
	twoProviders := fastmcp.New("skills")
	twoProviders.AddSkillsProvider(catalogProviderOf(t, nil))
	twoProviders.AddSkillsProvider(catalogProviderOf(t, map[string][]byte{"extra.md": []byte("shadowed")}))
	servers := map[string]*fastmcp.Server{"skill then provider": shadowServer(t), "two providers": twoProviders}
	for name, s := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, s)

			resources, err := c.ListResources(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			dir, err := rawDirectoryPage(t, s, "skill://review", "")
			if err != nil {
				t.Fatal(err)
			}

			for _, r := range resources {
				if strings.HasSuffix(r.URI, "extra.md") {
					t.Errorf("resources/list has %s", r.URI)
				}
			}
			if got := childNames(dir); slices.Contains(got, "extra.md text/markdown") {
				t.Errorf("directory read has %q", got)
			}
		})
	}
}

func TestAFileTheWinningSkillLacksIsNotFoundEvenWithoutAShadow(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkillsProvider(catalogProviderOf(t, nil))

	if got := readError(t, s, "skill://review/missing.md"); got.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", got)
	}
}

func TestAFailingLoaderFailsAReadAndIsLogged(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("skills", logs.logger())
	s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return nil, errors.New("database down")
	}))

	got := readError(t, s, "skill://review/SKILL.md")

	if got.Code == jsonrpc.CodeInvalidParams || len(logs.records) == 0 {
		t.Fatalf("got %v with %d log records", got, len(logs.records))
	}
}

func TestAddSkillsProviderAfterServingWhenTheExtensionIsRegistered(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", withTestStateKey())
	s.AddSkill(newSkill(t, "own", nil))
	c := fastmcptest.Connect(t, s)

	s.AddSkillsProvider(catalogProviderOf(t, nil))

	entries, err := c.ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %v", entries)
	}
}

func TestDirectoryReadAndReadAgreeOnEncodedSlashes(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(newSkill(t, "review", map[string][]byte{"refs/one.md": nil}))

	res, err := rawDirectoryPage(t, s, "skill://review%2Frefs", "")

	if err != nil || len(res.Resources) != 1 || res.Resources[0].Name != "one.md" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestReloadFailuresAreLoggedThroughTheServer(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")})
	p, err := fastmcp.NewSkillsDirectoryProvider([]string{root}, fastmcp.SkillsReloadOnRequest())
	if err != nil {
		t.Fatal(err)
	}
	logs := newLogRecorder()
	s := fastmcp.New("skills", logs.logger())
	s.AddSkillsProvider(p)
	writeFile(t, filepath.Join(root, "broken", "SKILL.md"), "not a skill")

	listedURIs(t, s)

	if len(logs.records) == 0 {
		t.Fatal("the server's logger saw nothing")
	}
}
