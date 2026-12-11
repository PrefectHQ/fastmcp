package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// mountedSum returns a started server that mounts, as "c", a child that
// serves "sum" with a tasks extension that gives it childMode. The parent
// has a tasks extension with parentOpts when parentOpts is not nil.
func mountedSum(t *testing.T, childMode tasks.Mode, parentOpts []tasks.Option) *fastmcp.Server {
	t.Helper()
	quiet := fastmcp.WithLogger(slog.New(slog.DiscardHandler))
	child := fastmcp.New("child", quiet, fastmcp.WithExtension(tasks.New(tasks.Tool("sum", childMode))))
	addSum(child)
	opts := []fastmcp.ServerOption{quiet}
	if parentOpts != nil {
		opts = append(opts, fastmcp.WithExtension(tasks.New(parentOpts...)))
	}
	parent := fastmcp.New("parent", opts...)
	parent.Mount(child, fastmcp.WithNamespace("c"))
	if err := parent.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Shutdown(context.Background()) })
	return parent
}

func TestAMountedServersTasksRunAtOnceWhenItsParentHasNoTasksExtension(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, mountedSum(t, tasks.Optional, nil))

	_, taskErr := c.CallToolTask(t.Context(), "c_sum", pair{1, 2})
	res, err := c.CallTool(t.Context(), "c_sum", pair{1, 2})

	if !errors.Is(taskErr, client.ErrNotATask) || err != nil || text(t, res) != "3" {
		t.Fatalf("got %v, then %+v, %v", taskErr, res, err)
	}
}

func TestAMountedServersRequiredToolIsRefusedWhenItsParentHasNoTasksExtension(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, mountedSum(t, tasks.Required, nil), true)

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "c_sum", Arguments: pair{1, 2}})
	if err != nil {
		t.Fatal(err)
	}

	want := `Tool "sum" only runs as a background task, which the client has to request by calling it directly.`
	if !res.IsError || text(t, res) != want {
		t.Fatalf("got %+v", res)
	}
}

func TestAParentsTasksExtensionRunsAMountedServersTasks(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		childMode  tasks.Mode
		parentOpts []tasks.Option
	}{
		"the child's mode":       {tasks.Optional, []tasks.Option{}},
		"the child's, required":  {tasks.Required, []tasks.Option{}},
		"the parent's mode wins": {tasks.Required, []tasks.Option{tasks.Tool("c_sum", tasks.Optional)}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, mountedSum(t, tc.childMode, tc.parentOpts))

			task, err := c.CallToolTask(t.Context(), "c_sum", pair{1, 2})
			if err != nil {
				t.Fatal(err)
			}
			res, err := task.Result(t.Context())

			if err != nil || text(t, res) != "3" {
				t.Fatalf("got %+v, %v", res, err)
			}
		})
	}
}

func TestAMountedServersRequiredToolNeedsTheExtensionThroughItsParent(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, mountedSum(t, tasks.Required, []tasks.Option{}), false)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "c_sum", Arguments: pair{1, 2}})

	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != -32021 {
		t.Fatalf("got %v", err)
	}
}

func TestAParentsForbiddenModeKeepsAMountedServerFromMakingATask(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, mountedSum(t, tasks.Optional, []tasks.Option{tasks.Tool("c_sum", tasks.Forbidden)}))

	_, err := c.CallToolTask(t.Context(), "c_sum", pair{1, 2})

	if !errors.Is(err, client.ErrNotATask) {
		t.Fatalf("got %v", err)
	}
}

func TestAMountedRequiredToolTheChildHidesAnswersAsAnUnknownTool(t *testing.T) {
	t.Parallel()
	quiet := fastmcp.WithLogger(slog.New(slog.DiscardHandler))
	parents := map[string][]fastmcp.ServerOption{
		"no tasks extension":                {quiet},
		"a tasks extension that configures": {quiet, fastmcp.WithExtension(tasks.New(tasks.Tool("sum", tasks.Optional)))},
	}
	for name, opts := range parents {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := fastmcp.New("parent", opts...)
			child := fastmcp.New("child", quiet, fastmcp.WithExtension(tasks.New(tasks.Tool("sum", tasks.Required))))
			addSum(child)
			child.Disable(fastmcp.Match{Names: []string{"sum"}})
			parent.Mount(child)
			if err := parent.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = parent.Shutdown(context.Background()) })
			cs := rawClient(t, parent, true)

			_, hidden := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "sum", Arguments: pair{1, 2}})
			_, absent := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "nothing", Arguments: pair{1, 2}})

			if hidden == nil || absent == nil || strings.ReplaceAll(hidden.Error(), "sum", "nothing") != absent.Error() {
				t.Fatalf("hidden %v, absent %v", hidden, absent)
			}
		})
	}
}
