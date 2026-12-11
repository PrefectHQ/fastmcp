package tasks_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

type name struct {
	Name string `json:"name"`
}

// addGreet registers "greet", which asks for a name in one round and for
// a greeting in the next, so its task takes three legs.
func addGreet(s *fastmcp.Server) {
	fastmcp.AddTool(s, "greet", func(ctx context.Context, _ none) (string, error) {
		who, err := fastmcp.Elicit[name](ctx, "who", "Who is there?")
		if err != nil {
			return "", err
		}
		how, err := fastmcp.ElicitValue[string](ctx, "how", "How do we greet them?")
		if err != nil {
			return "", err
		}
		return how.Value + " " + who.Value.Name + " " + fastmcp.Headers(ctx).Get("X-Trace"), nil
	})
}

// answer answers "Who is there?" with Ada and anything else with hello.
func answer(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	if message == "Who is there?" {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}, nil
	}
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "hello"}}, nil
}

func TestATaskAsksForInputOverEveryTransport(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, serve(t, tasks.New(tasks.Tool("greet", tasks.Optional)), addGreet),
				client.WithElicitationHandler(answer))

			res, err := c.CallTool(t.Context(), "greet", nil)
			if err != nil {
				t.Fatal(err)
			}

			if got := text(t, res); strings.TrimSpace(got) != "hello Ada" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// httptestServer serves s's handler on a loopback port until the test
// ends.
func httptestServer(t *testing.T, s *fastmcp.Server) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func TestALegReadsTheHeadersOfTheCallThatCreatedTheTask(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("greet", tasks.Optional)), addGreet)
	srv := httptestServer(t, s)
	c, err := client.Connect(t.Context(), client.HTTP(srv.URL, client.WithHTTPClient(srv.Client()), client.WithHeader("X-Trace", "trace-1")),
		client.WithElicitationHandler(answer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	res, err := c.CallTool(t.Context(), "greet", nil)
	if err != nil {
		t.Fatal(err)
	}

	if got := text(t, res); got != "hello Ada trace-1" {
		t.Fatalf("got %q", got)
	}
}

func TestAWaitingTaskReportsItsInputRequestsUnderKeysOfItsOwn(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("greet", tasks.Optional)), addGreet),
		client.WithElicitationHandler(answer))
	task, err := c.CallToolTask(t.Context(), "greet", nil)
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.Wait(t.Context(), "input_required")
	if err != nil {
		t.Fatal(err)
	}

	keys := slices.Collect(maps.Keys(got.InputRequests))
	if got.Status != "input_required" || len(keys) != 1 || !strings.HasPrefix(keys[0], task.ID()+":") ||
		!strings.Contains(string(got.InputRequests[keys[0]]), `"method":"elicitation/create"`) {
		t.Fatalf("got %+v", got)
	}
}

// addPair registers "pair", which asks two questions at once.
func addPair(s *fastmcp.Server) {
	fastmcp.AddTool(s, "pair", func(ctx context.Context, _ none) (string, error) {
		first, firstOK := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "first")
		second, secondOK := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "second")
		if !firstOK || !secondOK {
			ask := func(message string) *mcp.ElicitParams {
				return &mcp.ElicitParams{Message: message, RequestedSchema: map[string]any{"type": "object"}}
			}
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"first": ask("First?"), "second": ask("Second?")})
		}
		return first.Action + " " + second.Action, nil
	})
}

// parked creates a "pair" task, waits for it to ask for input, and
// returns it and the keys of its requests by the message of each.
func parked(t *testing.T, s *fastmcp.Server) (*client.ToolTask, map[string]string) {
	t.Helper()
	c := fastmcptest.Connect(t, s, client.WithElicitationHandler(answer))
	task, err := c.CallToolTask(t.Context(), "pair", nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := task.Wait(t.Context(), "input_required")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for key, raw := range waiting.InputRequests {
		var req struct {
			Params struct {
				Message string `json:"message"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		keys[req.Params.Message] = key
	}
	return task, keys
}

// update sends tasks/update for id with responses.
func update(ctx context.Context, cs *mcp.ClientSession, id string, responses map[string]any) error {
	_, err := mcp.CallCustomMethod[*updateParams, *ackResult](ctx, cs, "tasks/update", &updateParams{TaskID: id, InputResponses: responses})
	return err
}

var (
	accepted = map[string]any{"action": "accept", "content": map[string]any{}}
	declined = map[string]any{"action": "decline"}
)

func TestATaskWaitsForEveryAnswerBeforeItRunsAgain(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("pair", tasks.Optional)), addPair)
	cs := rawClient(t, s, true)
	task, keys := parked(t, s)

	if err := update(t.Context(), cs, task.ID(), map[string]any{keys["First?"]: accepted}); err != nil {
		t.Fatal(err)
	}
	half, err := getTask(t.Context(), cs, task.ID())
	if err != nil {
		t.Fatal(err)
	}
	if err = update(t.Context(), cs, task.ID(), map[string]any{keys["Second?"]: declined}); err != nil {
		t.Fatal(err)
	}
	done, err := task.Wait(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	if _, still := half.InputRequests[keys["Second?"]]; half.Status != "input_required" || len(half.InputRequests) != 1 || !still {
		t.Fatalf("after one answer got %+v", half)
	}
	if text(t, done.Result) != "accept decline" {
		t.Fatalf("got %+v", done)
	}
}

func TestAnUpdateWithKeysTheTaskIsNotWaitingOnDoesNothing(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("pair", tasks.Optional)), addPair)
	cs := rawClient(t, s, true)
	task, _ := parked(t, s)

	err := update(t.Context(), cs, task.ID(), map[string]any{"made-up": accepted})
	got, getErr := getTask(t.Context(), cs, task.ID())

	if err != nil || getErr != nil || got.Status != "input_required" || len(got.InputRequests) != 2 {
		t.Fatalf("got %+v, %v, %v", got, err, getErr)
	}
}

func TestAnUpdateOfATaskThatIsNotWaitingDoesNothing(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum)
	cs := rawClient(t, s, true)
	c := fastmcptest.Connect(t, s)
	task, err := c.CallToolTask(t.Context(), "sum", pair{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context(), ""); err != nil {
		t.Fatal(err)
	}

	err = update(t.Context(), cs, task.ID(), map[string]any{task.ID() + ":00": accepted})
	got, getErr := getTask(t.Context(), cs, task.ID())

	if err != nil || getErr != nil || got.Status != "completed" || text(t, got.Result) != "3" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestAnAnswerThatIsNotAnInputResponseIsRefused(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("pair", tasks.Optional)), addPair)
	cs := rawClient(t, s, true)
	task, keys := parked(t, s)

	err := update(t.Context(), cs, task.ID(), map[string]any{keys["First?"]: map[string]any{"nothing": "useful"}})

	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}
