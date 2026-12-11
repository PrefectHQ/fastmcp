package fastmcp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// outsideSecret denies every resource under skill://secret/.
var outsideSecret = fastmcp.AuthCheckFunc(func(_ context.Context, a fastmcp.AuthContext) (bool, error) {
	r, ok := a.Component.(*mcp.Resource)
	return !ok || !strings.HasPrefix(r.URI, "skill://secret/"), nil
})

// A skillGuard denies a caller the files of the skill secret, with
// middleware or with a component added after the skills.
type skillGuard struct {
	middleware []fastmcp.Middleware
	after      func(*fastmcp.Server)
}

// skillServers returns a server with the skills public and secret, where
// guard hides secret's files, and one with public alone.
func skillServers(t *testing.T, guard skillGuard) (guarded, absent *fastmcp.Server) {
	t.Helper()
	files := map[string][]byte{"refs/one.md": []byte("1")}
	guarded = fastmcp.New("skills", quiet(), fastmcp.WithMiddleware(guard.middleware...))
	guarded.AddSkill(newSkill(t, "public", files))
	guarded.AddSkill(newSkill(t, "secret", files))
	guard.after(guarded)
	absent = fastmcp.New("skills", quiet())
	absent.AddSkill(newSkill(t, "public", files))
	return guarded, absent
}

// skillGuards are the ways a caller may be denied a skill's files.
var skillGuards = map[string]skillGuard{
	"middleware": {[]fastmcp.Middleware{fastmcp.NewAuthMiddleware(outsideSecret)}, func(*fastmcp.Server) {}},
	"a guarded resource at a file's URI": {nil, func(s *fastmcp.Server) {
		fastmcp.AddResource(s, "skill://secret/refs/one.md", helloResource, needsAdmin)
	}},
}

// skillProbes asks for the secret skill in each way a client can.
var skillProbes = map[string]func(*testing.T, *fastmcp.Server) string{
	"list": func(t *testing.T, s *fastmcp.Server) string {
		t.Helper()
		return pageURIs(rawSkillsList(t, s))
	},
	"get": func(t *testing.T, s *fastmcp.Server) string {
		t.Helper()
		return answer(rawSkillGet(t, s, "skill://secret/SKILL.md"))
	},
	"directory": func(t *testing.T, s *fastmcp.Server) string {
		t.Helper()
		return answer(rawDirectoryPage(t, s, "skill://secret", ""))
	},
}

func TestASkillWithAFileTheCallerMayNotReadIsNotServed(t *testing.T) {
	t.Parallel()
	for guard, apply := range skillGuards {
		for probe, ask := range skillProbes {
			t.Run(guard+"/"+probe, func(t *testing.T) {
				t.Parallel()
				guarded, absent := skillServers(t, apply)
				if got, want := ask(t, guarded), ask(t, absent); got != want {
					t.Fatalf("got %s\nwant %s", got, want)
				}
			})
		}
	}
}

// rawSkillGet sends skills/get through a raw SDK client.
func rawSkillGet(t *testing.T, s *fastmcp.Server, uri string) (*skills.GetResult, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*skills.GetParams, *skills.GetResult](c, "skills/get"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return mcp.CallCustomMethod[*skills.GetParams, *skills.GetResult](t.Context(), cs, "skills/get", &skills.GetParams{URI: uri})
}
