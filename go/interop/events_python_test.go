//go:build interop

package interop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os/exec"
	"slices"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/events"
)

// eventsClient is the Python FastMCP events client the tests run.
const eventsClient = "testdata/events_python_client.py"

type commitPushed struct {
	Repo string `json:"repo"`
	N    int    `json:"n"`
}

type commitFilter struct {
	Repo string `json:"repo" mcpheader:"Repo"`
}

// eventsServer serves a Go events server over Streamable HTTP, with the
// event type "commit", filtered by repo, built with opts. It returns the
// server's URL, the event type, and the cursor before any event.
func eventsServer(t *testing.T, opts ...events.Option) (string, *events.Type[commitPushed], string) {
	t.Helper()
	x := events.New(opts...)
	commits := events.DefineFiltered(x, "commit", func(_ context.Context, c commitPushed, f commitFilter) (commitPushed, bool, error) {
		return c, c.Repo == f.Repo, nil
	}, events.Description("A commit was pushed."))
	s := fastmcp.New("events", fastmcp.WithExtension(x))
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		web.Close()
		_ = s.Shutdown(context.Background())
	})
	start, err := x.Log().Head(t.Context(), "commit")
	if err != nil {
		t.Fatal(err)
	}
	return web.URL, commits, start
}

// pythonEvents runs the Python events client with args, and decodes the
// JSON it prints into out.
func pythonEvents(t *testing.T, out any, args ...string) {
	t.Helper()
	// G204: every argument is a constant of this test or a value it made.
	cmd := exec.CommandContext(timeout(t), "uv", append([]string{"run", "--quiet", "--script", eventsClient}, args...)...) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stdout, out); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}
}

func TestPythonClientListsGoEventTypes(t *testing.T) {
	t.Parallel()
	url, _, _ := eventsServer(t)

	var types []struct {
		Name        string   `json:"name"`
		Delivery    []string `json:"delivery"`
		InputSchema struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"inputSchema"`
	}
	pythonEvents(t, &types, "list", url)

	if len(types) != 1 || types[0].Name != "commit" || !slices.Equal(types[0].Delivery, []string{"poll", "push"}) || fmt.Sprint(types[0].InputSchema.Properties["repo"]) != "map[type:string x-mcp-header:Repo]" {
		t.Fatalf("types = %+v", types)
	}
}

func TestPythonClientReceivesGoEvents(t *testing.T) {
	t.Parallel()
	cases := map[string][]events.Option{
		"push": nil,
		"poll": {events.WithoutPush()},
	}
	for delivery, opts := range cases {
		t.Run(delivery, func(t *testing.T) {
			t.Parallel()
			url, commits, start := eventsServer(t, opts...)
			for n, repo := range []string{"api", "web", "api", "api"} {
				if err := commits.Emit(t.Context(), commitPushed{repo, n + 1}, events.WithID(fmt.Sprint("c", n+1))); err != nil {
					t.Fatal(err)
				}
			}

			var got struct {
				Events []struct {
					ID   string       `json:"id"`
					Data commitPushed `json:"data"`
				} `json:"events"`
				Cursor string `json:"cursor"`
			}
			pythonEvents(t, &got, "subscribe", url, "commit", `{"repo":"api"}`, start, delivery, "3")

			ids := []string{}
			for _, e := range got.Events {
				ids = append(ids, fmt.Sprint(e.ID, " ", e.Data.Repo, " ", e.Data.N))
			}
			if want := []string{"c1 api 1", "c3 api 3", "c4 api 4"}; !slices.Equal(ids, want) || got.Cursor == start || got.Cursor == "" {
				t.Fatalf("events %v, cursor %q; want %v after %q", ids, got.Cursor, want, start)
			}
		})
	}
}
