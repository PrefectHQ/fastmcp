package fastmcp_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

func TestAPanickingLoaderLeavesOnlyItsOwnSkillsOut(t *testing.T) {
	t.Parallel()
	s := skillsServer(t, "own")
	fastmcp.AddResource(s, "data://x", returns("x", nil))
	s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		panic("db row unwrap")
	}))
	cs := connect(t, s)

	uris := listedURIs(t, s)
	resources, err := cs.ListResources(t.Context(), nil)

	if err != nil || !slices.Equal(uris, []string{"skill://own/SKILL.md"}) {
		t.Fatalf("skills %q, resources %v", uris, err)
	}
	if !slices.ContainsFunc(resources.Resources, func(r *mcp.Resource) bool { return r.URI == "data://x" }) {
		t.Fatalf("resources %v", resources.Resources)
	}
}

func TestAReadOrListLoadsTheSkillsOnce(t *testing.T) {
	t.Parallel()
	cases := map[string]func(ctx context.Context, cs *mcp.ClientSession) error{
		"read": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "skill://loaded/SKILL.md"})
			return err
		},
		"list": func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListResources(ctx, nil)
			return err
		},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var loads atomic.Int32
			loaded := newSkill(t, "loaded", nil)
			s := skillsServer(t, "own")
			s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
				loads.Add(1)
				return map[string]*skills.Skill{"loaded": loaded}, nil
			}))
			cs := connect(t, s)

			err := request(t.Context(), cs)

			if got := loads.Load(); err != nil || got != 1 {
				t.Fatalf("%d loads, %v", got, err)
			}
		})
	}
}
