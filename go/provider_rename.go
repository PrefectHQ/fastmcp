package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// renameTools returns p with each tool that names maps from served under
// its new name, and not under its old one.
func renameTools(p Provider, names map[string]string) Provider {
	r := &renamedTools{Provider: p, names: names, original: map[string]string{}}
	for from, to := range names {
		r.original[to] = from
	}
	if source, ok := p.(SkillSource); ok {
		return withSkills{r, source}
	}
	return r
}

// renamedTools is a provider whose tools are renamed.
type renamedTools struct {
	Provider
	// names maps an old name to its new one, and original a new name to
	// its old one.
	names, original map[string]string
}

func (r *renamedTools) servedServers() []*Server { return servedServers(r.Provider) }

func (r *renamedTools) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	tools, err := r.Provider.ListTools(ctx)
	return renamed(tools, func(t *mcp.Tool) {
		if to, ok := r.names[t.Name]; ok {
			t.Name = to
		}
	}), err
}

func (r *renamedTools) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	name := req.Params.Name
	if from, ok := r.original[name]; ok {
		name = from
	} else if _, renamed := r.names[name]; renamed {
		return nil, false, nil
	}
	params := *req.Params
	params.Name = name
	inner := *req
	inner.Params = &params
	return r.Provider.CallTool(ctx, &inner)
}

func (r *renamedTools) lookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	inner := name
	if from, ok := r.original[name]; ok {
		inner = from
	} else if _, renamed := r.names[name]; renamed {
		return nil, false
	}
	return toolNamed(listedTool(ctx, r.Provider, inner))(name)
}

// toolNamed returns a function that returns a copy of a found tool under
// another name.
func toolNamed(tool *mcp.Tool, found bool) func(name string) (*mcp.Tool, bool) {
	return func(name string) (*mcp.Tool, bool) {
		if !found {
			return nil, false
		}
		c := *tool
		c.Name = name
		return &c, true
	}
}

// withSkills is a provider wrapper that is a [SkillSource] because the
// provider it wraps is one.
type withSkills struct {
	Provider
	SkillSource
}

func (w withSkills) servedServers() []*Server { return servedServers(w.Provider) }

func (w withSkills) lookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	return listedTool(ctx, w.Provider, name)
}
