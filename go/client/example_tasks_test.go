package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// newBuildServer returns a server with the tasks extension of
// tasks_test.go, which runs "greet", "fail", and "forever" as background
// tasks and "now" at once. A greet task asks for a name.
func newBuildServer() *fastmcp.Server {
	s := fastmcp.New("builds", fastmcp.WithExtension(newTaskRunner()),
		fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))))
	for _, name := range []string{"greet", "fail", "forever", "now"} {
		addTool(s, name, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran " + name}}}, nil
		})
	}
	if err := s.Start(context.Background()); err != nil {
		log.Fatal(err)
	}
	return s
}

// greetAda answers a request for a name with "Ada".
func greetAda(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}, nil
}

func ExampleClient_CallToolTask() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory(), client.WithElicitationHandler(greetAda))
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	res, err := task.Result(ctx)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(task.ID(), text.Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: task-1 hello Ada
}

func ExampleClient_CallTool_task() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory(), client.WithElicitationHandler(greetAda))
	if err != nil {
		log.Fatal(err)
	}

	// CallTool follows a task to its result, as Python FastMCP's call_tool
	// does.
	res, err := c.CallTool(ctx, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: hello Ada
}

func ExampleToolTask() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	waiting, err := task.Wait(ctx, "input_required")
	if err != nil {
		log.Fatal(err)
	}
	for key := range waiting.InputRequests {
		fmt.Println(task.ID(), "waits for", key)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: task-1 waits for name
}

func ExampleToolTask_ID() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	for range 2 {
		task, err := c.CallToolTask(ctx, "forever", nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(task.ID())
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// task-1
	// task-2
}

func ExampleToolTask_Status() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "forever", nil)
	if err != nil {
		log.Fatal(err)
	}
	state, err := task.Status(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(state.Status, state.LastUpdatedAt)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: working 2026-12-10T00:00:01Z
}

func ExampleToolTask_Wait() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "fail", nil)
	if err != nil {
		log.Fatal(err)
	}
	// An empty status waits until the task ends.
	ended, err := task.Wait(ctx, "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ended.Status, ended.Error.Message)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: failed the build broke
}

func ExampleToolTask_Result() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "fail", nil)
	if err != nil {
		log.Fatal(err)
	}
	_, err = task.Result(ctx)
	var failed *client.ToolCallError
	fmt.Println(errors.As(err, &failed), failed.Message)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true the build broke
}

func ExampleToolTask_Cancel() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "forever", nil)
	if err != nil {
		log.Fatal(err)
	}
	if err = task.Cancel(ctx); err != nil {
		log.Fatal(err)
	}
	ended, err := task.Wait(ctx, "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ended.Status)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: cancelled
}

func ExampleTask() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "forever", nil)
	if err != nil {
		log.Fatal(err)
	}
	state, err := task.Status(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(state.ID, state.Status, *state.PollIntervalMs)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: task-1 working 1
}

func ExampleTaskStatus() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory(), client.WithElicitationHandler(greetAda))
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	var status client.TaskStatus = "input_required"
	state, err := task.Wait(ctx, status)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(state.Status == status)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}

func ExampleErrNotATask() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallToolTask(ctx, "now", nil)
	fmt.Println(errors.Is(err, client.ErrNotATask))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}

// ownTransport is a transport of the caller's own, which the client cannot
// read raw messages from.
type ownTransport struct{ mcp.Transport }

func ExampleErrRawUnsupported() {
	ctx := context.Background()
	c, err := client.Connect(ctx, ownTransport{newBuildServer().InMemory()})
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallToolTask(ctx, "greet", nil)
	fmt.Println(errors.Is(err, client.ErrRawUnsupported))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}
