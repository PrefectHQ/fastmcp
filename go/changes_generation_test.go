package fastmcp_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// generationProbe records the ChangeGeneration each tools/list sees.
type generationProbe struct {
	fastmcp.BaseMiddleware
	seen atomic.Uint64
}

func (p *generationProbe) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	p.seen.Store(fastmcp.ChangeGeneration(ctx))
	return next(ctx, req)
}

func greetOnce(context.Context, struct{}) (string, error) { return "hi", nil }

// generationAfter lists tools, makes the change, lists again, and
// returns the generation each list saw.
func generationAfter(t *testing.T, s *fastmcp.Server, probe *generationProbe, change func(context.Context, *client.Client)) (before, after uint64) {
	t.Helper()
	ctx := t.Context()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	before = probe.seen.Load()
	change(ctx, c)
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	return before, probe.seen.Load()
}

func TestChangeGenerationMovesOnEveryChangeThatCanAlterWhatACallerSees(t *testing.T) {
	t.Parallel()
	cases := map[string]func(s, child *fastmcp.Server) func(context.Context, *client.Client){
		"server disable": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { s.Disable(fastmcp.Match{Names: []string{"hello"}}) }
		},
		"server enable": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { s.Enable(fastmcp.Match{Names: []string{"hello"}}) }
		},
		"component add": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { fastmcp.AddTool(s, "added", greetOnce) }
		},
		"component remove": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { s.RemoveTool("hello") }
		},
		"version filter": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { s.AddVersionFilter(fastmcp.VersionFilter{GTE: "1"}) }
		},
		"transform": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) {
				s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"hello": {Name: "hi"}}))
			}
		},
		"notify": func(s, _ *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { s.NotifyToolsChanged() }
		},
		"mounted child change": func(_, child *fastmcp.Server) func(context.Context, *client.Client) {
			return func(context.Context, *client.Client) { fastmcp.AddTool(child, "later", greetOnce) }
		},
		"per-caller rule": func(*fastmcp.Server, *fastmcp.Server) func(context.Context, *client.Client) {
			return func(ctx context.Context, c *client.Client) {
				if _, err := c.CallTool(ctx, "restrict", nil); err != nil {
					t.Error(err)
				}
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			probe := &generationProbe{}
			s := fastmcp.New("gen", fastmcp.WithMiddleware(probe))
			fastmcp.AddTool(s, "hello", greetOnce)
			fastmcp.AddTool(s, "restrict", func(ctx context.Context, _ struct{}) (string, error) {
				return "ok", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"hello"}})
			})
			child := fastmcp.New("child")
			s.Mount(child)
			before, after := generationAfter(t, s, probe, change(s, child))
			if after <= before {
				t.Fatalf("generation went from %d to %d", before, after)
			}
		})
	}
}

func TestChangeGenerationStaysPutWithoutAChange(t *testing.T) {
	t.Parallel()
	probe := &generationProbe{}
	s := fastmcp.New("gen", fastmcp.WithMiddleware(probe))
	before, after := generationAfter(t, s, probe, func(context.Context, *client.Client) {})
	if before != after {
		t.Fatalf("generation went from %d to %d", before, after)
	}
}

func TestChangeGenerationIsZeroOutsideARequest(t *testing.T) {
	t.Parallel()
	if got := fastmcp.ChangeGeneration(context.Background()); got != 0 {
		t.Fatalf("got %d", got)
	}
}
