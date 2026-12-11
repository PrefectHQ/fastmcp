package fastmcp_test

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// skilledBackend serves the skill deploy, with a file besides SKILL.md.
func skilledBackend() *fastmcp.Server {
	s := fastmcp.New("skilled")
	s.AddSkill(deploySkill())
	return s
}

func TestAProxyServesTheBackendsSkillsWhenAsked(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []fastmcp.ProxyOption
		want []string
	}{
		"with WithProxySkills": {[]fastmcp.ProxyOption{fastmcp.WithProxySkills()}, []string{"skill://deploy/SKILL.md"}},
		"without":              {nil, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front := fastmcp.New("front")
			front.AddSkillsProvider(fastmcp.NewProxyProvider(fastmcp.ProxyTransport(skilledBackend().InMemory()), tc.opts...))
			c := fastmcptest.Connect(t, front)
			entries, err := c.ListSkills(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.URI)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestAProxiedSkillReadsAsTheBackendsSkill(t *testing.T) {
	t.Parallel()
	front := fastmcp.New("front")
	front.AddSkillsProvider(fastmcp.NewProxyProvider(fastmcp.ProxyTransport(skilledBackend().InMemory()), fastmcp.WithProxySkills()))
	c := fastmcptest.Connect(t, front)
	skill, err := c.ReadSkill(t.Context(), "skill://deploy/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if notes, _ := skill.File("notes.txt"); string(notes) != "be careful" {
		t.Fatalf("got %q", notes)
	}
}

// craftedSkills answers skills/list with entries, and with a next cursor
// on every page when endless is set.
type craftedSkills struct {
	fastmcp.BaseMiddleware
	entries []skills.Entry
	endless bool
}

func (m craftedSkills) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method != "skills/list" {
		return next(ctx, method, req)
	}
	res := &skills.ListResult{Skills: m.entries}
	if m.endless {
		res.NextCursor = "more"
	}
	return res, nil
}

// deploySkill is the skill skilledBackend serves.
func deploySkill() *skills.Skill {
	return skills.Must(skills.New("deploy", "Deploy a service.", "Run the deploy tool.", map[string][]byte{"notes.txt": []byte("be careful")}))
}

func TestAProxyLeavesOutABackendSkillItCannotTrust(t *testing.T) {
	t.Parallel()
	entry := func(change func(*skills.Entry)) skills.Entry {
		e := deploySkill().Entry()
		change(&e)
		return e
	}
	cases := map[string]struct {
		entry skills.Entry
		want  []string
	}{
		"a skill it can read":          {entry(func(*skills.Entry) {}), []string{"deploy"}},
		"an upper-case scheme":         {entry(func(e *skills.Entry) { e.URI = "SKILL://deploy/SKILL.md" }), nil},
		"a URI that is not a SKILL.md": {entry(func(e *skills.Entry) { e.URI = "skill://deploy/README.md" }), nil},
		"another scheme":               {entry(func(e *skills.Entry) { e.URI = "file://deploy/SKILL.md" }), nil},
		"too many files":               {entry(func(e *skills.Entry) { e.Resources = make([]skills.Resource, 513) }), nil},
		"too many bytes":               {entry(func(e *skills.Entry) { e.Resources[0].Size = 17 << 20 }), nil},
		"a file it cannot read":        {entry(func(e *skills.Entry) { e.Resources[0].URI = "skill://deploy/missing.txt" }), nil},
		"a file that does not match":   {entry(func(e *skills.Entry) { e.Resources[0].Digest = "sha256:" + strings.Repeat("0", 64) }), nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backend := fastmcp.New("skilled", fastmcp.WithMiddleware(craftedSkills{entries: []skills.Entry{tc.entry}}))
			backend.AddSkill(deploySkill())
			p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithProxySkills())
			catalog, err := p.Skills(t.Context())
			if got := slices.Sorted(maps.Keys(catalog)); err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestAProxyReportsABackendWhoseSkillsItCannotList(t *testing.T) {
	t.Parallel()
	cases := map[string]fastmcp.Middleware{
		"a list that pages without end": craftedSkills{endless: true},
		"a list that fails":             failingSkillsList{},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backend := fastmcp.New("skilled", fastmcp.WithMiddleware(m))
			backend.AddSkill(deploySkill())
			p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithProxySkills())
			if _, err := p.Skills(t.Context()); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

// failingSkillsList fails skills/list.
type failingSkillsList struct{ fastmcp.BaseMiddleware }

func (failingSkillsList) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "skills/list" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "no skills today"}
	}
	return next(ctx, method, req)
}

func TestAProxyReadsTheBackendsSkillsOncePerCacheTime(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(skilledBackend().InMemory()), fastmcp.WithProxySkills())
	first, err := p.Skills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Skills(t.Context())
	if err != nil || first["deploy"] != second["deploy"] {
		t.Fatalf("read again: %v", err)
	}
}

// changingSkills is a skill loader whose skills a test can replace.
type changingSkills struct {
	mu     sync.Mutex
	skills map[string]*skills.Skill
}

func (c *changingSkills) Skills(context.Context) (map[string]*skills.Skill, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.skills), nil
}

func (c *changingSkills) set(name string, skill *skills.Skill) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skills[name] = skill
}

// countedReads counts the resources/read requests a server receives.
type countedReads struct {
	fastmcp.BaseMiddleware
	reads *atomic.Int32
}

func (m countedReads) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "resources/read" {
		m.reads.Add(1)
	}
	return next(ctx, method, req)
}

// A refresh reads only the skills whose entries changed: an entry with
// the same files, sizes, and digests is the skill the proxy already read.
func TestAProxyReadsOnlyTheBackendSkillsThatChanged(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	backend := fastmcp.New("skilled", fastmcp.WithMiddleware(countedReads{reads: &reads}))
	source := &changingSkills{skills: map[string]*skills.Skill{"deploy": deploySkill()}}
	backend.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(source.Skills))
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithProxySkills(), fastmcp.WithProxyCacheTTL(0))
	var got []string
	refresh := func() {
		catalog, err := p.Skills(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		notes, _ := catalog["deploy"].File("notes.txt")
		got = append(got, fmt.Sprintf("%d reads, %s", reads.Load(), notes))
	}

	refresh()
	refresh()
	source.set("deploy", skills.Must(skills.New("deploy", "Deploy a service.", "Run the deploy tool.", map[string][]byte{"notes.txt": []byte("be quick")})))
	refresh()

	want := []string{"2 reads, be careful", "2 reads, be careful", "4 reads, be quick"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestAProxyHasNoSkillsFromABackendWithoutThem(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(weatherServer().InMemory()), fastmcp.WithProxySkills())
	catalog, err := p.Skills(t.Context())
	if err != nil || len(catalog) != 0 {
		t.Fatalf("got %v, %v", catalog, err)
	}
}
