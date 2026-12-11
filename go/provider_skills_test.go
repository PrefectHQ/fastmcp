package fastmcp_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

func TestAMountedServersSkillsAreListedInItsNamespace(t *testing.T) {
	t.Parallel()
	child := directoryServer(t, opsTree(t))
	child.AddSkill(newSkill(t, "own", nil))
	gateway := fastmcp.New("gateway")
	gateway.Mount(child, fastmcp.WithNamespace("team"))
	c := fastmcptest.Connect(t, gateway)

	uris := listedURIs(t, gateway)
	skill, err := c.ReadSkill(t.Context(), "skill://team/ops/deploy/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"skill://team/ops/deploy/SKILL.md", "skill://team/own/SKILL.md", "skill://team/review/SKILL.md"}
	slices.Sort(uris)
	if !slices.Equal(uris, want) {
		t.Fatalf("uris %q", uris)
	}
	if _, ok := skill.File("scripts/run.md"); !ok || skill.Name() != "deploy" {
		t.Fatalf("skill %q", skill.Name())
	}
}

func TestMountingASkillsServerOnAServingServerPanics(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	child.AddSkill(newSkill(t, "own", nil))
	gateway := fastmcp.New("gateway")
	gateway.MCP()

	msg := panicMessage(func() { gateway.Mount(child) })

	if !strings.Contains(msg, "Mount after the server started serving") {
		t.Fatalf("panic %q", msg)
	}
}

func TestAReloadThatChangesTheSkillsNotifiesListeners(t *testing.T) {
	t.Parallel()
	root := skillTree(t, map[string]string{"review/SKILL.md": skillMD("review")})
	p, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("skills")
	s.AddSkillsProvider(p)
	_, got := listening(t, s)

	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "later", "SKILL.md"), skillMD("later"))
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}

	if event := <-got; event != "resources" || len(got) != 0 {
		t.Fatalf("got %q and %d more", event, len(got))
	}
}

// skillsServer returns a server with the skills extension and the skills
// named, and no other component.
func skillsServer(t *testing.T, names ...string) *fastmcp.Server {
	t.Helper()
	s := fastmcp.New("skills")
	for _, name := range names {
		s.AddSkill(newSkill(t, name, nil))
	}
	return s
}

func TestASkillThatWouldNestInAnotherIsLeftOut(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		build func(t *testing.T) *fastmcp.Server
		want  []string
	}{
		"a mounted skill inside the server's own": {func(t *testing.T) *fastmcp.Server {
			t.Helper()
			s := skillsServer(t, "ops")
			s.Mount(skillsServer(t, "deploy"), fastmcp.WithNamespace("ops"))
			return s
		}, []string{"skill://ops/SKILL.md"}},
		"a later skill around an earlier one": {func(t *testing.T) *fastmcp.Server {
			t.Helper()
			s := skillsServer(t, "own")
			s.Mount(skillsServer(t, "x"), fastmcp.WithNamespace("team"))
			s.Mount(skillsServer(t, "team"))
			return s
		}, []string{"skill://own/SKILL.md", "skill://team/x/SKILL.md"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			uris := listedURIs(t, c.build(t))

			slices.Sort(uris)
			if !slices.Equal(uris, c.want) {
				t.Fatalf("uris %q", uris)
			}
		})
	}
}

// hidingSkillsMiddleware removes the skill named secret from skills/list.
type hidingSkillsMiddleware struct{ fastmcp.BaseMiddleware }

func (hidingSkillsMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	if list, ok := res.(*skills.ListResult); ok {
		list.Skills = slices.DeleteFunc(list.Skills, func(e skills.Entry) bool { return e.URI == "skill://secret/SKILL.md" })
	}
	return res, err
}

func TestAMountedServersMiddlewareDecidesWhichSkillsTheParentServes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		middleware fastmcp.Middleware
		want       []string
	}{
		"none":       {fastmcp.BaseMiddleware{}, []string{"skill://own/SKILL.md", "skill://public/SKILL.md", "skill://secret/SKILL.md"}},
		"refuses":    {stubbingMiddleware{methods: []string{"skills/list"}, err: errBoom}, []string{"skill://own/SKILL.md"}},
		"filters":    {hidingSkillsMiddleware{}, []string{"skill://own/SKILL.md", "skill://public/SKILL.md"}},
		"wrong type": {stubbingMiddleware{methods: []string{"skills/list"}, res: &mcp.CallToolResult{}}, []string{"skill://own/SKILL.md"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := skillsServer(t, "public", "secret")
			child.AddMiddleware(c.middleware)
			parent := skillsServer(t, "own")
			parent.Mount(child)

			uris := listedURIs(t, parent)

			slices.Sort(uris)
			if !slices.Equal(uris, c.want) {
				t.Fatalf("uris %q", uris)
			}
		})
	}
}
