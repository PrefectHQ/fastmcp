package fastmcp

import (
	"context"
	"testing"
)

func TestAMountedServerListsOutsideARequest(t *testing.T) {
	t.Parallel()
	child := New("child")
	AddTool(child, "tool", func(context.Context, struct{}) (string, error) { return "", nil })
	child.MCP()

	tools, err := (&mountedServer{child: child}).ListTools(context.Background())

	if err != nil || len(tools) != 1 || tools[0].Name != "tool" {
		t.Fatalf("got %v, %v", tools, err)
	}
}

func TestChangesForwardedRoundALoopStop(t *testing.T) {
	t.Parallel()
	a, b := New("a"), New("b")
	a.forwardChanges(&mountedServer{child: b})
	b.forwardChanges(&mountedServer{child: a})
	var got changeSet
	a.changes.listen(func(set changeSet) { got |= set })

	b.changes.publish(toolsChanged)

	if got != toolsChanged {
		t.Fatalf("got %v", got)
	}
}

func TestAMountedServerFindsAToolOutsideARequest(t *testing.T) {
	t.Parallel()
	grandchild := New("grandchild")
	AddTool(grandchild, "tool", func(context.Context, struct{}) (string, error) { return "", nil })
	child := New("child")
	child.Mount(grandchild)

	tool, found := (&mountedServer{child: child}).lookupTool(context.Background(), "tool")

	if !found || tool.Name != "tool" {
		t.Fatalf("got %v, %v", tool, found)
	}
}
