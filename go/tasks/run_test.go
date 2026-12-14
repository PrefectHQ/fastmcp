package tasks_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

type none struct{}

type pair struct {
	A int `json:"a"`
	B int `json:"b"`
}

// serve returns a started server with ext and the tools add registers, and
// shuts it down when the test ends.
func serve(t *testing.T, ext *tasks.Extension, add func(*fastmcp.Server)) *fastmcp.Server {
	t.Helper()
	s := fastmcp.New("tasks-test", fastmcp.WithExtension(ext), fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	add(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

// addSum registers "sum", which adds its arguments.
func addSum(s *fastmcp.Server) {
	fastmcp.AddTool(s, "sum", func(_ context.Context, p pair) (string, error) {
		return strconv.Itoa(p.A + p.B), nil
	})
}

func text(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatalf("got no content in %+v", res)
	}
	block, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("got %T", res.Content[0])
	}
	return block.Text
}

func TestATaskReturnsTheCallsResult(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum))

			task, err := c.CallToolTask(t.Context(), "sum", pair{2, 3})
			if err != nil {
				t.Fatal(err)
			}
			res, err := task.Result(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if got := text(t, res); got != "5" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestCallToolFollowsATaskToItsResult(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("sum", tasks.Required)), addSum))

	res, err := c.CallTool(t.Context(), "sum", pair{4, 5})
	if err != nil {
		t.Fatal(err)
	}

	if got := text(t, res); got != "9" {
		t.Fatalf("got %q", got)
	}
}

func TestATaskReportsItsFields(t *testing.T) {
	t.Parallel()
	ext := tasks.New(tasks.TTL(90*time.Second), tasks.Tool("sum", tasks.Optional, tasks.PollInterval(2*time.Second)))
	c := fastmcptest.Connect(t, serve(t, ext, addSum))
	task, err := c.CallToolTask(t.Context(), "sum", pair{1, 1})
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.Wait(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	if got.Status != "completed" || *got.TTLMs != 90000 || *got.PollIntervalMs != 2000 || len(task.ID()) != 43 ||
		len(got.CreatedAt) != len("2026-12-11T10:00:00.000000+00:00") || got.LastUpdatedAt < got.CreatedAt {
		t.Fatalf("got %+v, id %q", got, task.ID())
	}
}

func TestToolsWithoutATaskModeRunAtOnce(t *testing.T) {
	t.Parallel()
	ext := tasks.New(tasks.Tool("sum", tasks.Forbidden))
	c := fastmcptest.Connect(t, serve(t, ext, func(s *fastmcp.Server) {
		addSum(s)
		fastmcp.AddTool(s, "other", func(context.Context, none) (string, error) { return "now", nil })
	}))

	for _, name := range []string{"sum", "other"} {
		_, err := c.CallToolTask(t.Context(), name, nil)

		if !errors.Is(err, client.ErrNotATask) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

// wireTask is a task as tasks/get returns it.
type wireTask struct {
	mcp.ResultBase
	TaskID        string                     `json:"taskId"`
	Status        string                     `json:"status"`
	StatusMessage string                     `json:"statusMessage,omitempty"`
	ResultType    string                     `json:"resultType"`
	Result        *mcp.CallToolResult        `json:"result,omitempty"`
	Error         *jsonrpc.Error             `json:"error,omitempty"`
	InputRequests map[string]json.RawMessage `json:"inputRequests,omitempty"`
}

type taskParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

type updateParams struct {
	mcp.ParamsBase
	TaskID         string         `json:"taskId"`
	InputResponses map[string]any `json:"inputResponses"`
}

type ackResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

// addWireMethods registers the tasks methods with c.
func addWireMethods(c *mcp.Client) {
	_ = mcp.AddSendingCustomMethod[*taskParams, *wireTask](c, "tasks/get")
	_ = mcp.AddSendingCustomMethod[*updateParams, *ackResult](c, "tasks/update")
	_ = mcp.AddSendingCustomMethod[*taskParams, *ackResult](c, "tasks/cancel")
}

// getTask sends tasks/get for id.
func getTask(ctx context.Context, cs *mcp.ClientSession, id string) (*wireTask, error) {
	return mcp.CallCustomMethod[*taskParams, *wireTask](ctx, cs, "tasks/get", &taskParams{TaskID: id})
}

// rawClient connects a go-sdk client to s in memory that declares the
// tasks extension when declare is true, and registers the tasks methods
// with the wire types of this test.
func rawClient(t *testing.T, s *fastmcp.Server, declare bool) *mcp.ClientSession {
	t.Helper()
	caps := &mcp.ClientCapabilities{}
	if declare {
		caps.AddExtension(tasks.ExtensionID, nil)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "raw", Version: "0"}, &mcp.ClientOptions{Capabilities: caps})
	addWireMethods(c)
	cs, err := c.Connect(t.Context(), s.InMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestAnOptionalToolRunsAtOnceForAClientWithoutTheExtension(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum), false)

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "sum", Arguments: pair{1, 2}})
	if err != nil {
		t.Fatal(err)
	}

	if got := text(t, res); got != "3" {
		t.Fatalf("got %q", got)
	}
}

func TestARequiredToolRefusesAClientWithoutTheExtension(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, serve(t, tasks.New(tasks.Tool("sum", tasks.Required)), addSum), false)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "sum", Arguments: pair{1, 2}})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != -32021 || string(rpcErr.Data) != `{"requiredCapabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}}}` {
		t.Fatalf("got %v", err)
	}
}

func TestAToolErrorCompletesTheTaskWithAnErrorResult(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("boom", tasks.Optional)), func(s *fastmcp.Server) {
		fastmcp.AddTool(s, "boom", func(context.Context, none) (string, error) {
			return "", errors.New("the build broke")
		})
	}))
	task, err := c.CallToolTask(t.Context(), "boom", nil)
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.Wait(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	if got.Status != "completed" || !got.Result.IsError || text(t, got.Result) != "Error calling tool 'boom': the build broke" {
		t.Fatalf("got %+v", got)
	}
}

func TestAProtocolErrorFailsTheTask(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("refuse", tasks.Optional)), func(s *fastmcp.Server) {
		fastmcp.AddTool(s, "refuse", func(context.Context, none) (string, error) {
			return "", &jsonrpc.Error{Code: -32042, Message: "not today", Data: []byte(`{"retry":true}`)}
		})
	}))
	task, err := c.CallToolTask(t.Context(), "refuse", nil)
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.Wait(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	if got.Status != "failed" || got.Error.Code != -32042 || got.StatusMessage != "not today" || string(got.Error.Data) != `{"retry":true}` {
		t.Fatalf("got %+v", got)
	}
}

// unencodable serves the tool "odd", whose result does not marshal to
// JSON.
type unencodable struct{ fastmcp.BaseProvider }

func (unencodable) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "odd", InputSchema: map[string]any{"type": "object"}}}, nil
}

func (unencodable) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "odd" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{}, StructuredContent: func() {}}, true, nil
}

func TestAResultThatDoesNotMarshalFailsTheTask(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("odd", tasks.Optional)), func(s *fastmcp.Server) {
		s.AddProvider(unencodable{})
	}))
	task, err := c.CallToolTask(t.Context(), "odd", nil)
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.Wait(t.Context(), "")

	if err != nil || got.Status != "failed" || got.Error.Code != jsonrpc.CodeInternalError {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestATaskIsForgottenItsTTLAfterItEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := serve(t, tasks.New(tasks.TTL(time.Minute), tasks.Tool("sum", tasks.Optional)), addSum)
		cs := rawClient(t, s, true)
		id := finishedSum(t, fastmcptest.Connect(t, s))

		// The task ended at most one poll before finishedSum returned, and
		// a poll is well under a second.
		time.Sleep(time.Minute - time.Second)
		_, before := getTask(t.Context(), cs, id)
		time.Sleep(2 * time.Second)
		_, after := getTask(t.Context(), cs, id)

		if before != nil || code(after) != jsonrpc.CodeInvalidParams {
			t.Fatalf("got %v, then %v", before, after)
		}
	})
}

func TestACompletedTasksResultIsRefusedOnceTheCallerCannotSeeItsTool(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("sum", tasks.Required)), addSum)
	c := fastmcptest.Connect(t, s)
	task, err := c.CallToolTask(t.Context(), "sum", pair{2, 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(t.Context(), "completed"); err != nil {
		t.Fatal(err)
	}
	s.Disable(fastmcp.Match{Names: []string{"sum"}})

	_, err = task.Result(t.Context())

	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInternalError || rpcErr.Message != "Component not found for task: tool:sum" {
		t.Fatalf("got %v", err)
	}
}
