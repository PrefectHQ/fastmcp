package fastmcp_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestOppositeMountsOnTwoGoroutinesRefuseOne(t *testing.T) {
	t.Parallel()
	a, b := fastmcp.New("a"), fastmcp.New("b")
	panics := make(chan string, 2)
	var wg sync.WaitGroup
	for _, mount := range []func(){func() { a.Mount(b) }, func() { b.Mount(a) }} {
		wg.Go(func() { panics <- panicMessage(mount) })
	}

	wg.Wait()
	close(panics)

	var refused int
	for msg := range panics {
		if msg != "" {
			refused++
		}
	}
	if refused != 1 {
		t.Fatalf("%d mounts refused", refused)
	}
}

func TestAChildServedOnItsOwnStopsOnlyWhenEveryHolderHasStopped(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"parent stops first": {"child start", "parent start", "parent stop", "child stop"},
		"child stops first":  {"parent start", "child start", "child stop", "parent stop"},
		"only the parent":    {"parent start", "parent stop"},
		"only the child":     {"child start", "child stop"},
	}
	for name, order := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			events := make(chan string, 8)
			child := fastmcp.New("child")
			child.AddProvider(lifespanProvider{events: events})
			parent := fastmcp.New("parent")
			parent.Mount(child)
			steps := map[string]func(context.Context) error{
				"child start": child.Start, "child stop": child.Shutdown,
				"parent start": parent.Start, "parent stop": parent.Shutdown,
			}
			last := len(order) - 1

			var errs []error
			for _, step := range order[:last] {
				errs = append(errs, steps[step](t.Context()))
			}
			beforeLast := drain(events)
			errs = append(errs, steps[order[last]](t.Context()))
			afterLast := drain(events)

			if err := errors.Join(errs...); err != nil || !slices.Equal(beforeLast, []string{"start"}) || !slices.Equal(afterLast, []string{"stop"}) {
				t.Fatalf("before the last step %q, after it %q, %v", beforeLast, afterLast, err)
			}
		})
	}
}

// drain returns the events waiting in events.
func drain(events chan string) []string {
	var got []string
	for len(events) > 0 {
		got = append(got, <-events)
	}
	return got
}

// countingListMiddleware counts the tools/list requests it sees.
type countingListMiddleware struct {
	fastmcp.BaseMiddleware
	lists *atomic.Int32
}

func (m countingListMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest,
	next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult],
) (*mcp.ListToolsResult, error) {
	m.lists.Add(1)
	return next(ctx, req)
}

func TestCheckingACallShowsNoMiddlewareBelowAList(t *testing.T) {
	t.Parallel()
	var lists atomic.Int32
	grandchild := weatherServer(fastmcp.WithMiddleware(countingListMiddleware{lists: &lists}))
	child := fastmcp.New("child")
	child.Mount(grandchild, fastmcp.WithNamespace("gr"))
	parent := fastmcp.New("parent")
	parent.Mount(child, fastmcp.WithNamespace("ch"))

	res := callTool(t, connect(t, parent), "ch_gr_forecast", map[string]any{"city": "Oslo"})

	if res.IsError || lists.Load() != 0 {
		t.Fatalf("result %+v, lists %d", res, lists.Load())
	}
}

// countingProvider serves one tool, other, and counts its lists.
type countingProvider struct {
	fastmcp.BaseProvider
	lists *atomic.Int32
}

func (p countingProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	p.lists.Add(1)
	return []*mcp.Tool{{Name: "other", InputSchema: map[string]any{"type": "object"}}}, nil
}

func TestOneCallListsEachProviderOnce(t *testing.T) {
	t.Parallel()
	var lists atomic.Int32
	child := fastmcp.New("child")
	child.AddProvider(countingProvider{lists: &lists})
	child.Mount(weatherServer(), fastmcp.WithNamespace("gr"))
	parent := fastmcp.New("parent")
	parent.Mount(child, fastmcp.WithNamespace("ch"))

	res := callTool(t, connect(t, parent), "ch_gr_forecast", map[string]any{"city": "Oslo"})

	if res.IsError || lists.Load() != 1 {
		t.Fatalf("result %+v, lists %d", res, lists.Load())
	}
}
