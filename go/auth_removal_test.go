package fastmcp_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// whileRemoving adds a guarded component with add, then removes it with
// remove while four goroutines keep making requests against it, and does
// that cycles times. Each goroutine has made one request before the
// removal starts.
func whileRemoving(cycles int, add, remove, request func()) {
	for range cycles {
		add()
		var wg, ready sync.WaitGroup
		stop := make(chan struct{})
		for range 4 {
			ready.Add(1)
			wg.Go(func() {
				request()
				ready.Done()
				for {
					select {
					case <-stop:
						return
					default:
						request()
					}
				}
			})
		}
		ready.Wait()
		remove()
		close(stop)
		wg.Wait()
	}
}

// TestRemovingAGuardedComponentNeverServesItToADeniedCaller removes
// admin-only components while a caller with only the read scope asks for
// them: their handlers must never run.
func TestRemovingAGuardedComponentNeverServesItToADeniedCaller(t *testing.T) {
	t.Parallel()
	var ran atomic.Int64
	run := func() { ran.Add(1) }
	cases := map[string]struct {
		add     func(*fastmcp.Server)
		remove  func(*fastmcp.Server)
		request func(context.Context, *mcp.ClientSession)
	}{
		"tool": {
			func(s *fastmcp.Server) {
				fastmcp.AddTool(s, "secret", func(context.Context, struct{}) (string, error) { run(); return "", nil }, needsAdmin)
			},
			func(s *fastmcp.Server) { s.RemoveTool("secret") },
			func(ctx context.Context, cs *mcp.ClientSession) {
				_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}})
			},
		},
		"resource": {
			func(s *fastmcp.Server) {
				fastmcp.AddResource(s, "data://secret", func(context.Context) (string, error) { run(); return "", nil }, needsAdmin)
			},
			func(s *fastmcp.Server) { s.RemoveResource("data://secret") },
			func(ctx context.Context, cs *mcp.ClientSession) {
				_, _ = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://secret"})
			},
		},
		"template": {
			func(s *fastmcp.Server) {
				fastmcp.AddResourceTemplate(s, "secret://{id}", func(context.Context, idParams) (string, error) { run(); return "", nil }, needsAdmin)
			},
			func(s *fastmcp.Server) { s.RemoveResourceTemplate("secret://{id}") },
			func(ctx context.Context, cs *mcp.ClientSession) {
				_, _ = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "secret://1"})
			},
		},
		"prompt": {
			func(s *fastmcp.Server) {
				fastmcp.AddPrompt(s, "secret", func(context.Context, struct{}) (string, error) { run(); return "", nil }, needsAdmin)
			},
			func(s *fastmcp.Server) { s.RemovePrompt("secret") },
			func(ctx context.Context, cs *mcp.ClientSession) {
				_, _ = cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "secret"})
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("racing", withTestStateKey(), quiet())
			cs := connectAs(t, s, "read")
			whileRemoving(100, func() { c.add(s) }, func() { c.remove(s) }, func() { c.request(t.Context(), cs) })
		})
	}
	t.Cleanup(func() {
		if n := ran.Load(); n > 0 {
			t.Errorf("a denied caller ran a guarded handler %d times", n)
		}
	})
}
