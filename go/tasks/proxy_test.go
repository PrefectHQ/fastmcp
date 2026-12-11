package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// proxyOfSum returns a started proxy of a backend that serves "sum", with
// a tasks extension that gives the proxied tool mode.
func proxyOfSum(t *testing.T, mode tasks.Mode) *fastmcp.Server {
	t.Helper()
	backend := fastmcp.New("backend", fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	addSum(backend)
	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(backend.InMemory()),
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithExtension(tasks.New(tasks.Tool("sum", mode))))
	if err := proxy.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Shutdown(context.Background()) })
	return proxy
}

func TestAProxiedToolRunsAtOnceWhateverItsMode(t *testing.T) {
	t.Parallel()
	modes := map[string]tasks.Mode{"optional": tasks.Optional, "required": tasks.Required}
	for name, mode := range modes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, proxyOfSum(t, mode))

			_, taskErr := c.CallToolTask(t.Context(), "sum", pair{1, 2})
			res, err := c.CallTool(t.Context(), "sum", pair{1, 2})

			if !errors.Is(taskErr, client.ErrNotATask) || err != nil || text(t, res) != "3" {
				t.Fatalf("got %v, then %+v, %v", taskErr, res, err)
			}
		})
	}
}

func TestAProxiedToolIsNotListedAsATask(t *testing.T) {
	t.Parallel()
	found := executions(listedTools(t, proxyOfSum(t, tasks.Required)))

	if len(found) != 0 {
		t.Fatalf("listed %v", found)
	}
}
