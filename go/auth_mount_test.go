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

// A mountGuard hides the tool secret and the resource data://secret of a
// mounted server: with checks of the mounted server's own, or with the
// parent's middleware.
type mountGuard struct {
	parent []fastmcp.ServerOption
	secret interface {
		fastmcp.ToolOption
		fastmcp.ResourceOption
	}
}

var mountGuards = map[string]mountGuard{
	"the child's checks": {nil, needsAdmin},
	"the parent's middleware": {
		[]fastmcp.ServerOption{fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(adminTagged))},
		fastmcp.Tags("admin"),
	},
}

// adminTagged denies a component tagged admin to a caller without the
// admin scope, without saying which scope, so that a refusal reads as one
// for a component the server does not serve.
var adminTagged = fastmcp.AuthCheckFunc(func(_ context.Context, a fastmcp.AuthContext) (bool, error) {
	return !slices.Contains(a.Tags(), "admin") || a.Token != nil && slices.Contains(a.Token.Scopes, "admin"), nil
})

// mountedSecret returns a server that mounts, in the namespace c, a server
// with the tool public and, unless absent, the tool secret and the
// resource data://secret, which guard hides from a caller without the
// admin scope. The parent's tool inprocess answers with the tools
// fastmcp.ListTools returns, and inprocess_read with what
// fastmcp.ReadResource returns for the secret resource.
func mountedSecret(guard mountGuard, absent bool) *fastmcp.Server {
	child := fastmcp.New("child", withTestStateKey(), quiet())
	fastmcp.AddTool(child, "public", hello)
	if !absent {
		fastmcp.AddTool(child, "secret", hello, guard.secret)
		fastmcp.AddResource(child, "data://secret", helloResource, guard.secret)
	}
	parent := fastmcp.New("parent", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, guard.parent...)...)
	parent.Mount(child, fastmcp.WithNamespace("c"))
	fastmcp.AddTool(parent, "inprocess", func(ctx context.Context, _ struct{}) (string, error) {
		tools, err := fastmcp.ListTools(ctx)
		names := make([]string, 0, len(tools))
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		return strings.Join(names, ","), err
	})
	fastmcp.AddTool(parent, "inprocess_read", func(ctx context.Context, _ struct{}) (string, error) {
		_, err := fastmcp.ReadResource(ctx, "data://c/secret")
		return fmt.Sprintf("not found: %t, error: %v", errors.Is(err, fastmcp.ErrNotFound), err), nil
	})
	return parent
}

// mountProbes ask the parent for the mounted secret tool in each way.
var mountProbes = map[string]func(context.Context, *mcp.ClientSession) string{
	"list": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.ListTools(ctx, nil))
	},
	"call": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.CallTool(ctx, &mcp.CallToolParams{Name: "c_secret", Arguments: map[string]any{}}))
	},
	"read": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://c/secret"}))
	},
	"in-process read": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.CallTool(ctx, &mcp.CallToolParams{Name: "inprocess_read", Arguments: map[string]any{}}))
	},
	"in-process list": func(ctx context.Context, cs *mcp.ClientSession) string {
		return answer(cs.CallTool(ctx, &mcp.CallToolParams{Name: "inprocess", Arguments: map[string]any{}}))
	},
}

func TestAMountedComponentIsHiddenByItsChecksAndByTheParents(t *testing.T) {
	t.Parallel()
	for guard, g := range mountGuards {
		for probe, ask := range mountProbes {
			t.Run(guard+"/"+probe, func(t *testing.T) {
				t.Parallel()
				hidden := ask(t.Context(), connectAs(t, mountedSecret(g, false), "read"))
				absent := ask(t.Context(), connectAs(t, mountedSecret(g, true), "read"))
				shown := ask(t.Context(), connectAs(t, mountedSecret(g, false), "admin"))
				if hidden != absent || hidden == shown {
					t.Fatalf("hidden: %s\nabsent: %s\nshown: %s", hidden, absent, shown)
				}
			})
		}
	}
}

// mountedSkills returns a server that mounts one with the skills public
// and, unless absent, secret. parent and child are each server's
// middleware, and after runs on the mounted server once it has its skills.
func mountedSkills(t *testing.T, parent, child []fastmcp.Middleware, after func(*fastmcp.Server), absent bool) *fastmcp.Server {
	t.Helper()
	files := map[string][]byte{"refs/one.md": []byte("1")}
	mounted := fastmcp.New("child", quiet(), fastmcp.WithMiddleware(child...))
	mounted.AddSkill(newSkill(t, "public", files))
	if !absent {
		mounted.AddSkill(newSkill(t, "secret", files))
		after(mounted)
	}
	s := fastmcp.New("parent", quiet(), fastmcp.WithMiddleware(parent...))
	s.Mount(mounted)
	return s
}

func TestAMountedSkillWithAFileTheCallerMayNotReadIsNotServed(t *testing.T) {
	t.Parallel()
	guard := []fastmcp.Middleware{fastmcp.NewAuthMiddleware(outsideSecret)}
	guards := map[string]struct {
		parent, child []fastmcp.Middleware
		after         func(*fastmcp.Server)
	}{
		"the parent's middleware": {guard, nil, func(*fastmcp.Server) {}},
		"the child's middleware":  {nil, guard, func(*fastmcp.Server) {}},
		"a guarded resource of the child's": {nil, nil, func(s *fastmcp.Server) {
			fastmcp.AddResource(s, "skill://secret/refs/one.md", helloResource, needsAdmin)
		}},
	}
	for name, g := range guards {
		for probe, ask := range skillProbes {
			t.Run(name+"/"+probe, func(t *testing.T) {
				t.Parallel()
				got := ask(t, mountedSkills(t, g.parent, g.child, g.after, false))
				want := ask(t, mountedSkills(t, g.parent, g.child, g.after, true))
				if got != want {
					t.Fatalf("got %s\nwant %s", got, want)
				}
			})
		}
	}
}
