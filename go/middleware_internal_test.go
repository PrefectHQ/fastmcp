package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// childLookup checks that a mounted server's middleware looks up the
// mounted server's own components.
type childLookup struct {
	BaseMiddleware
	notes func(string)
}

func (m childLookup) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	_, ok := LookupTool(ctx, "child-tool")
	m.notes(fmt.Sprint("child finds child-tool: ", ok))
	return next(ctx, req)
}

// mounting runs every tools/call through a child server's chain, ending
// at terminal, as mounting a server does.
type mounting struct {
	BaseMiddleware
	child    *Server
	terminal mcp.MethodHandler
	notes    func(string)
}

func (m mounting) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, _ CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := m.child.serveChain(ctx, "tools/call", req, m.terminal)
	m.notes(fmt.Sprint("parent sees: ", err))
	_, ok := LookupTool(ctx, "child-tool")
	m.notes(fmt.Sprint("parent finds child-tool: ", ok))
	return res, err
}

func TestAMountedChainRunsInsideItsParentsWithItsOwnLookups(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var notes []string
	note := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		notes = append(notes, s)
	}
	terminal := func(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
		if method == "tools/list" {
			return &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "child-tool"}}}, nil
		}
		return nil, Errorf("child refused")
	}
	child := New("child", WithMiddleware(childLookup{notes: note}))
	parent := New("parent", WithMiddleware(mounting{child: child, terminal: terminal, notes: note}))

	res, err := connectInternal(t, parent, nil).CallTool(t.Context(), &mcp.CallToolParams{Name: "child-tool"})
	if err != nil {
		t.Fatal(err)
	}

	text, _ := res.Content[0].(*mcp.TextContent)
	mu.Lock()
	defer mu.Unlock()
	want := []string{"child finds child-tool: true", "parent sees: child refused", "parent finds child-tool: false"}
	if !res.IsError || text.Text != "child refused" || !slices.Equal(notes, want) {
		t.Fatalf("got %+v and notes %q", res, notes)
	}
}

// accessRule allows a read unless it holds an error.
type accessRule struct {
	BaseMiddleware
	err error
}

func (m accessRule) CheckResourceAccess(context.Context, *mcp.ReadResourceRequest) error {
	return m.err
}

func TestCheckResourceAccessReturnsTheFirstRefusal(t *testing.T) {
	t.Parallel()
	first, second := errors.New("first"), errors.New("second")
	tests := []struct {
		name       string
		middleware []Middleware
		want       error
	}{
		{"no middleware", nil, nil},
		{"every middleware allows", []Middleware{BaseMiddleware{}, accessRule{}}, nil},
		{"the first refusal wins", []Middleware{accessRule{}, accessRule{err: first}, accessRule{err: second}}, first},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := New("s", WithMiddleware(tc.middleware...))

			err := s.checkResourceAccess(t.Context(), &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "file:///x"}})

			if err != tc.want { //nolint:errorlint // the same error value must come back
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestTheMiddlewareListKeepsTheOrderAdded(t *testing.T) {
	t.Parallel()
	a, b := accessRule{err: errors.New("a")}, accessRule{err: errors.New("b")}
	s := New("s", WithMiddleware(a))
	s.AddMiddleware(b)

	if got := s.middlewareList(); !slices.Equal(got, []Middleware{a, b}) {
		t.Fatalf("got %v", got)
	}
}

func TestMiddlewareAndItsGenerationBecomeVisibleTogether(t *testing.T) {
	t.Parallel()
	s := New("chain")
	before := s.generation.Load()
	// Observe the snapshot a new request could take while announcement of
	// the middleware change is still in progress.
	s.changes.listeners = append([]func(changeSet, int){func(changeSet, int) {
		if s.mu.TryLock() {
			defer s.mu.Unlock()
			if len(s.middleware) > 0 && s.generation.Load() == before {
				t.Error("new middleware was visible with the previous cache generation")
			}
		}
	}}, s.changes.listeners...)
	s.AddMiddleware(BaseMiddleware{})
}
