package tasks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

type month struct {
	Month string `json:"month"`
}

// addReport registers "report", which takes a while.
func addReport(s *fastmcp.Server) {
	fastmcp.AddTool(s, "report", func(ctx context.Context, in month) (string, error) {
		fastmcp.Progress(ctx, 1, 2, "counting")
		return "report for " + in.Month, nil
	})
}

// connectTo starts s and connects a client to it in memory. The example
// calls stop at its end, which closes the client and shuts s down; a
// deferred call would not run after log.Fatal.
func connectTo(s *fastmcp.Server, opts ...client.Option) (c *client.Client, stop func()) {
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		log.Fatal(err)
	}
	c, err := client.Connect(ctx, s.InMemory(), opts...)
	if err != nil {
		log.Fatal(err)
	}
	return c, func() {
		if err := c.Close(); err != nil {
			log.Fatal(err)
		}
		if err := s.Shutdown(ctx); err != nil {
			log.Fatal(err)
		}
	}
}

// firstText returns the text of a result's first content block.
func firstText(res *mcp.CallToolResult) string {
	block, _ := res.Content[0].(*mcp.TextContent)
	return block.Text
}

// reportServer returns a server that serves "report" with a tasks
// extension configured by opts.
func reportServer(opts ...tasks.Option) *fastmcp.Server {
	s := fastmcp.New("reports", fastmcp.WithExtension(tasks.New(opts...)))
	addReport(s)
	return s
}

func ExampleNew() {
	s := fastmcp.New("reports", fastmcp.WithExtension(tasks.New(
		tasks.Tool("report", tasks.Optional),
	)))
	fastmcp.AddTool(s, "report", func(ctx context.Context, in month) (string, error) {
		fastmcp.Progress(ctx, 1, 2, "counting")
		return "report for " + in.Month, nil
	})

	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		log.Fatal(err)
	}
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	// The client follows the task to its result.
	res, err := c.CallTool(ctx, "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	block, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(block.Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	if err := s.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
	// Output: report for May
}

func ExampleTool() {
	c, stop := connectTo(reportServer(tasks.Tool("report", tasks.Required)))
	ctx := context.Background()

	task, err := c.CallToolTask(ctx, "report", month{"June"})
	if err != nil {
		log.Fatal(err)
	}
	res, err := task.Result(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(firstText(res))
	stop()
	// Output: report for June
}

func ExampleMode() {
	for _, mode := range []tasks.Mode{tasks.Forbidden, tasks.Optional, tasks.Required} {
		c, stop := connectTo(reportServer(tasks.Tool("report", mode)))
		_, err := c.CallToolTask(context.Background(), "report", month{"May"})
		fmt.Println(mode, "runs as a task:", err == nil)
		stop()
	}
	// Output:
	// forbidden runs as a task: false
	// optional runs as a task: true
	// required runs as a task: true
}

func ExampleForbidden() {
	c, stop := connectTo(reportServer(tasks.Tool("report", tasks.Forbidden)))

	_, err := c.CallToolTask(context.Background(), "report", month{"May"})
	fmt.Println(errors.Is(err, client.ErrNotATask))
	stop()
	// Output: true
}

func ExampleOptional() {
	s := reportServer(tasks.Tool("report", tasks.Optional))
	c, stop := connectTo(s)

	// The client declares the tasks extension, so the call runs as a task.
	task, err := c.CallToolTask(context.Background(), "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(task.ID() != "")
	stop()
	// Output: true
}

func ExampleRequired() {
	c, stop := connectTo(reportServer(tasks.Tool("report", tasks.Required)))
	ctx := context.Background()

	task, err := c.CallToolTask(ctx, "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	ended, err := task.Wait(ctx, "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ended.Status)
	stop()
	// Output: completed
}

func ExamplePollInterval() {
	c, stop := connectTo(reportServer(tasks.Tool("report", tasks.Optional, tasks.PollInterval(2*time.Second))))

	task, err := c.CallToolTask(context.Background(), "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	state, err := task.Status(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(*state.PollIntervalMs)
	stop()
	// Output: 2000
}

func ExampleToolOption() {
	var opts []tasks.ToolOption
	opts = append(opts, tasks.PollInterval(time.Second))
	c, stop := connectTo(reportServer(tasks.Tool("report", tasks.Optional, opts...)))

	task, err := c.CallToolTask(context.Background(), "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	state, err := task.Status(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(*state.PollIntervalMs)
	stop()
	// Output: 1000
}

func ExampleTTL() {
	c, stop := connectTo(reportServer(tasks.TTL(time.Hour), tasks.Tool("report", tasks.Optional)))

	task, err := c.CallToolTask(context.Background(), "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	state, err := task.Status(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(*state.TTLMs)
	stop()
	// Output: 3600000
}

func ExampleConcurrency() {
	c, stop := connectTo(reportServer(tasks.Concurrency(2), tasks.Tool("report", tasks.Optional)))
	ctx := context.Background()

	for _, m := range []string{"May", "June", "July"} {
		res, err := c.CallTool(ctx, "report", month{m})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(firstText(res))
	}
	stop()
	// Output:
	// report for May
	// report for June
	// report for July
}

func ExampleMaxTasks() {
	c, stop := connectTo(reportServer(tasks.MaxTasks(1), tasks.Tool("report", tasks.Optional)))
	ctx := context.Background()

	if _, err := c.CallToolTask(ctx, "report", month{"May"}); err != nil {
		log.Fatal(err)
	}
	// The first task is kept for its TTL after it ends, so it still
	// counts.
	_, err := c.CallToolTask(ctx, "report", month{"June"})
	fmt.Println(err)
	stop()
	// Output: calling "tools/call": Too many background tasks on this server: it holds 1, the most it may. Try again when some have ended and expired.
}

func ExampleMaxTasksPerCaller() {
	c, stop := connectTo(reportServer(tasks.MaxTasksPerCaller(1), tasks.Tool("report", tasks.Optional)))
	ctx := context.Background()

	if _, err := c.CallToolTask(ctx, "report", month{"May"}); err != nil {
		log.Fatal(err)
	}
	// Every caller without a token is one caller.
	_, err := c.CallToolTask(ctx, "report", month{"June"})
	fmt.Println(err)
	stop()
	// Output: calling "tools/call": Too many background tasks for this caller: it holds 1, the most it may. Try again when some have ended and expired.
}

func ExampleOption() {
	opts := []tasks.Option{
		tasks.TTL(time.Hour),
		tasks.Concurrency(4),
		tasks.Tool("report", tasks.Optional),
	}
	c, stop := connectTo(reportServer(opts...))

	res, err := c.CallTool(context.Background(), "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(firstText(res))
	stop()
	// Output: report for May
}

type approval struct {
	Approved bool `json:"approved"`
}

func ExampleExtension() {
	s := fastmcp.New("deploys", fastmcp.WithExtension(tasks.New(
		tasks.Tool("deploy", tasks.Required),
	)))
	// The task asks for approval: its status turns input_required, and
	// it runs again with the answer once the client sends it.
	fastmcp.AddTool(s, "deploy", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[approval](ctx, "approve", "Deploy to production?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value.Approved {
			return "not deployed", nil
		}
		return "deployed", nil
	})

	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approved": true}}, nil
	}
	c, stop := connectTo(s, client.WithElicitationHandler(approve))
	res, err := c.CallTool(context.Background(), "deploy", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(firstText(res))
	stop()
	// Output: deployed
}

func ExampleExtensionID() {
	c, stop := connectTo(reportServer(tasks.Tool("report", tasks.Optional)))

	_, advertised := c.Capabilities().Extensions[tasks.ExtensionID]
	fmt.Println(tasks.ExtensionID, advertised)
	stop()
	// Output: io.modelcontextprotocol/tasks true
}

func ExampleExtension_Identifier() {
	fmt.Println(tasks.New().Identifier())
	// Output: io.modelcontextprotocol/tasks
}

func ExampleExtension_Methods() {
	// The extension serves tasks/get, tasks/update, and tasks/cancel.
	fmt.Println(len(tasks.New().Methods()))
	// Output: 3
}

func ExampleExtension_InterceptToolCall() {
	ext := tasks.New(tasks.Tool("report", tasks.Optional))
	next := func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran at once"}}}, nil
	}

	// A tool with no mode passes straight to next.
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "other"}}
	res, err := ext.InterceptToolCall(context.Background(), req, next)
	if err != nil {
		log.Fatal(err)
	}
	call, _ := res.(*mcp.CallToolResult)
	fmt.Println(firstText(call))
	// Output: ran at once
}

func ExampleExtension_Start() {
	ctx := context.Background()
	ext := tasks.New()
	// Server.Start and Server.Run call Start; it starts the worker that
	// runs the tasks.
	if err := ext.Start(ctx); err != nil {
		log.Fatal(err)
	}
	if err := ext.Stop(ctx); err != nil {
		log.Fatal(err)
	}
	fmt.Println("started and stopped")
	// Output: started and stopped
}

func ExampleExtension_Stop() {
	s := reportServer(tasks.Tool("report", tasks.Optional))
	c, stop := connectTo(s)
	ctx := context.Background()
	task, err := c.CallToolTask(ctx, "report", month{"May"})
	if err != nil {
		log.Fatal(err)
	}

	// Server.Shutdown calls Stop, which forgets every task.
	if err = s.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
	if err = s.Start(ctx); err != nil {
		log.Fatal(err)
	}
	_, err = task.Status(ctx)
	fmt.Println(strings.HasSuffix(err.Error(), "not found"))
	stop()
	// Output: true
}

// relay is a provider that forwards "lookup" to another server, so the
// tool cannot run as a task here.
type relay struct{ fastmcp.BaseProvider }

func (relay) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "lookup", InputSchema: map[string]any{"type": "object"}}}, nil
}

func (relay) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "lookup" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found"}}}, true, nil
}

func (relay) ForbidsTasks(context.Context, string) bool { return true }

func ExampleForbidder() {
	s := fastmcp.New("relay", fastmcp.WithExtension(tasks.New(tasks.Tool("lookup", tasks.Optional))))
	s.AddProvider(relay{})
	c, stop := connectTo(s)

	_, err := c.CallToolTask(context.Background(), "lookup", nil)
	fmt.Println(errors.Is(err, client.ErrNotATask))
	stop()
	// Output: true
}

// listedExecution posts tools/list to the server at url and returns the
// execution field of each tool, as JSON.
func listedExecution(url string) []string {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientInfo":{"name":"example","version":"0"},` +
		`"io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/list")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	_, data, _ := strings.Cut(string(raw), "data: ")
	var answer struct {
		Result struct {
			Tools []struct {
				Name      string
				Execution json.RawMessage
			}
		}
	}
	if err := json.Unmarshal([]byte(data), &answer); err != nil {
		log.Fatal(err)
	}
	var out []string
	for _, tool := range answer.Result.Tools {
		out = append(out, strings.TrimSpace(tool.Name+" "+string(tool.Execution)))
	}
	return out
}

func ExampleExtension_AdvertiseTool() {
	s := fastmcp.New("reports", fastmcp.WithExtension(tasks.New(tasks.Tool("report", tasks.Required))))
	addReport(s)
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		log.Fatal(err)
	}
	web := httptest.NewServer(s.Handler())

	for _, line := range listedExecution(web.URL) {
		fmt.Println(line)
	}
	web.Close()
	if err := s.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
	// Output:
	// ping
	// report {"taskSupport":"required"}
}
