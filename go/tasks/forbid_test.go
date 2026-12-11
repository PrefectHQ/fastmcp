package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// remote is a provider whose tools "far" and "near" answer "remote", and
// that forbids tasks for "far", as a provider that forwards its calls to
// another server would.
type remote struct{ fastmcp.BaseProvider }

func (remote) ListTools(context.Context) ([]*mcp.Tool, error) {
	schema := map[string]any{"type": "object"}
	return []*mcp.Tool{{Name: "far", InputSchema: schema}, {Name: "near", InputSchema: schema}}, nil
}

func (remote) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "far" && req.Params.Name != "near" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "remote"}}}, true, nil
}

func (remote) ForbidsTasks(_ context.Context, tool string) bool { return tool == "far" }

// A placement serves remote's tools on a server, under names that start
// with prefix.
type placement struct {
	prefix string
	add    func(*fastmcp.Server)
}

var placements = map[string]placement{
	"added":      {"", func(s *fastmcp.Server) { s.AddProvider(remote{}) }},
	"namespaced": {"r_", func(s *fastmcp.Server) { s.AddProvider(remote{}, fastmcp.WithNamespace("r")) }},
	"renamed": {"x_", func(s *fastmcp.Server) {
		s.AddProvider(remote{}, fastmcp.WithToolNames(map[string]string{"far": "x_far", "near": "x_near"}))
	}},
	"mounted": {"c_r_", func(s *fastmcp.Server) {
		child := fastmcp.New("child", fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
		child.AddProvider(remote{}, fastmcp.WithNamespace("r"))
		s.Mount(child, fastmcp.WithNamespace("c"))
	}},
}

// remoteServer returns a started server that serves remote's tools as at
// places them, with a tasks extension that gives both tools mode.
func remoteServer(t *testing.T, at placement, mode tasks.Mode) *fastmcp.Server {
	t.Helper()
	ext := tasks.New(tasks.Tool(at.prefix+"far", mode), tasks.Tool(at.prefix+"near", mode))
	s := fastmcp.New("parent", fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithExtension(ext))
	at.add(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func TestAToolWhoseProviderForbidsTasksRunsAtOnce(t *testing.T) {
	t.Parallel()
	modes := map[string]tasks.Mode{"optional": tasks.Optional, "required": tasks.Required}
	for place, at := range placements {
		for modeName, mode := range modes {
			t.Run(place+" "+modeName, func(t *testing.T) {
				t.Parallel()
				c := fastmcptest.Connect(t, remoteServer(t, at, mode))

				_, farErr := c.CallToolTask(t.Context(), at.prefix+"far", map[string]any{})
				near, nearErr := c.CallToolTask(t.Context(), at.prefix+"near", map[string]any{})

				if !errors.Is(farErr, client.ErrNotATask) || nearErr != nil || near == nil {
					t.Fatalf("far %v, near %v %v", farErr, near, nearErr)
				}
			})
		}
	}
}

// taggedRemote is remote with "far" tagged "old".
type taggedRemote struct{ remote }

func (taggedRemote) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{
		Name: "far", InputSchema: map[string]any{"type": "object"},
		Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []any{"old"}}},
	}}, nil
}

// twinServer returns a started server that gives "far" mode, with the
// tools build adds, and with every component tagged "old" disabled.
func twinServer(t *testing.T, mode tasks.Mode, build func(*fastmcp.Server)) *fastmcp.Server {
	t.Helper()
	quiet := fastmcp.WithLogger(slog.New(slog.DiscardHandler))
	s := fastmcp.New("parent", quiet, fastmcp.WithExtension(tasks.New(tasks.Tool("far", mode))))
	build(s)
	s.Disable(fastmcp.Match{Tags: []string{"old"}})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

// mountWith mounts on s a server with the tools build adds.
func mountWith(s *fastmcp.Server, build func(*fastmcp.Server)) {
	child := fastmcp.New("child", fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	build(child)
	s.Mount(child)
}

func TestATwinThatStandsInForADisabledToolDecidesWhetherItRunsAsATask(t *testing.T) {
	t.Parallel()
	ownOld := func(s *fastmcp.Server) {
		fastmcp.AddTool(s, "far", func(context.Context, struct{}) (string, error) { return "own", nil }, fastmcp.Tags("old"))
	}
	plain := func(s *fastmcp.Server) {
		fastmcp.AddTool(s, "far", func(context.Context, struct{}) (string, error) { return "local", nil })
	}
	cases := map[string]struct {
		build  func(*fastmcp.Server)
		asTask bool
	}{
		"a forbidding twin of an own tool": {func(s *fastmcp.Server) {
			ownOld(s)
			mountWith(s, func(c *fastmcp.Server) { c.AddProvider(remote{}) })
		}, false},
		"a plain twin of a forbidding tool": {func(s *fastmcp.Server) {
			mountWith(s, func(c *fastmcp.Server) { c.AddProvider(taggedRemote{}) })
			mountWith(s, plain)
		}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := twinServer(t, tasks.Required, c.build)
			cl := fastmcptest.Connect(t, s)

			_, err := cl.CallToolTask(t.Context(), "far", map[string]any{})
			listed := executions(listedTools(t, s))

			if (err == nil) != c.asTask || (listed["far"] != nil) != c.asTask {
				t.Fatalf("task call %v, listed %v", err, listed)
			}
		})
	}
}

// logged is a user's provider that wraps another and says so.
type logged struct {
	fastmcp.BaseProvider
	inner fastmcp.Provider
}

func (l logged) ListTools(ctx context.Context) ([]*mcp.Tool, error) { return l.inner.ListTools(ctx) }

func (l logged) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	return l.inner.CallTool(ctx, req)
}

func (l logged) ToolOwner(_ context.Context, name string) (fastmcp.Provider, string) {
	return l.inner, name
}

func TestAUsersWrapperPassesItsProvidersForbidderThrough(t *testing.T) {
	t.Parallel()
	s := remoteServer(t, placement{"", func(s *fastmcp.Server) { s.AddProvider(logged{inner: remote{}}) }}, tasks.Optional)
	c := fastmcptest.Connect(t, s)

	_, err := c.CallToolTask(t.Context(), "far", map[string]any{})

	if !errors.Is(err, client.ErrNotATask) {
		t.Fatalf("got %v", err)
	}
}
