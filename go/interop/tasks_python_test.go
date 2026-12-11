//go:build interop

package interop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// tasksServeEnv makes the test binary serve tasksServer on stdio instead
// of running tests, so the Python client can start it.
const tasksServeEnv = "FASTMCP_INTEROP_SERVE_TASKS"

const tasksScript = "testdata/tasks_python_client.py"

func init() {
	if os.Getenv(tasksServeEnv) == "1" {
		if err := tasksServer().Run(context.Background()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}
}

type addends struct {
	A int `json:"a"`
	B int `json:"b"`
}

type visitor struct {
	Name string `json:"name"`
}

// tasksServer runs each of its tools as a background task.
func tasksServer() *fastmcp.Server {
	s := fastmcp.New("Go Tasks", fastmcp.WithExtension(tasks.New(
		tasks.Tool("sum", tasks.Optional),
		tasks.Tool("greet", tasks.Required),
		tasks.Tool("pair", tasks.Optional),
		tasks.Tool("wait", tasks.Optional),
		tasks.Tool("refuse", tasks.Optional),
	)))
	fastmcp.AddTool(s, "sum", func(_ context.Context, in addends) (string, error) {
		return strconv.Itoa(in.A + in.B), nil
	})
	fastmcp.AddTool(s, "greet", func(ctx context.Context, _ none) (string, error) {
		who, err := fastmcp.Elicit[visitor](ctx, "who", "Who is there?")
		if err != nil {
			return "", err
		}
		return "hello " + who.Value.Name, nil
	})
	fastmcp.AddTool(s, "pair", func(ctx context.Context, _ none) (string, error) {
		first, firstOK := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "first")
		second, secondOK := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "second")
		if !firstOK || !secondOK {
			ask := func(message string) *mcp.ElicitParams {
				return &mcp.ElicitParams{Message: message, RequestedSchema: map[string]any{
					"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}},
				}}
			}
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"first": ask("First?"), "second": ask("Second?")})
		}
		return fmt.Sprintf("%v %v", first.Content["value"], second.Content["value"]), nil
	})
	fastmcp.AddTool(s, "wait", func(ctx context.Context, _ none) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	fastmcp.AddTool(s, "refuse", func(context.Context, none) (string, error) {
		return "", &jsonrpc.Error{Code: -32042, Message: "not today"}
	})
	return s
}

// runTasksClient runs the Python client with args and returns what it
// printed.
func runTasksClient(t *testing.T, args ...string) map[string]string {
	t.Helper()
	// G204: every argument is a constant of this test, the path of its own
	// binary, or the URL of its own test server.
	cmd := exec.CommandContext(timeout(t), "uv", append([]string{"run", "--quiet", "--script", tasksScript}, args...)...) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}
	return got
}

func TestPythonClientDrivesGoTasks(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := tasksServer()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	want := map[string]string{
		"sum":            "5",
		"greet":          "hello Ada",
		"pair":           "first second",
		"wait started":   "working",
		"wait cancelled": "cancelled",
		"refuse":         "failed -32042 not today",
		"greet asks":     "Who is there?",
		"greet answered": "hello Ada",
	}
	cases := map[string][]string{
		"stdio": {"stdio", self},
		"http":  {"http", srv.URL},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := runTasksClient(t, args...)

			if !maps.Equal(got, want) {
				t.Fatalf("got %q\nwant %q", got, want)
			}
		})
	}
}
