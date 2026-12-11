package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// callThrough runs a tools/call for name through m's OnCallTool, with a
// next that returns res.
func callThrough(t *testing.T, m fastmcp.Middleware, name string, res mcp.Result) (mcp.Result, error) {
	t.Helper()
	return m.OnCallTool(t.Context(), request(name, ""), func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return res, nil
	})
}

// taskResult is the kind of result an extension returns for a tools/call
// in place of a tool result.
type taskResult struct {
	mcp.ResultBase
	Task map[string]string `json:"task"`
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// encodedLen returns the length of a result's JSON.
func encodedLen(t *testing.T, res mcp.Result) int {
	t.Helper()
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

func TestResponseLimitingLeavesASmallResultAlone(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 1000})
	small := textResult("small")

	res, err := callThrough(t, m, "echo", small)

	if err != nil || res != small || len(logs.all()) != 0 {
		t.Errorf("got %v, %v with %d warnings, want the same result", res, err, len(logs.all()))
	}
}

func TestResponseLimitingTruncatesALargeResultToFit(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 200})
	big := textResult(strings.Repeat("abc", 500))
	big.Meta = mcp.Meta{"trace": "t1"}
	big.IsError = true

	res, err := callThrough(t, m, "echo", big)
	if err != nil {
		t.Fatal(err)
	}
	got := toolResult(t, res)
	text := firstText(res)
	if !strings.HasSuffix(text, "\n\n[Response truncated due to size limit]") || !strings.HasPrefix(text, "abcabc") {
		t.Errorf("text = %q", text)
	}
	if n := encodedLen(t, got); n > 200 || n < 190 {
		t.Errorf("the result is %d bytes, want just under 200", n)
	}
	if got.Meta["trace"] != "t1" || !got.IsError || len(got.Content) != 1 {
		t.Errorf("result = %+v, want _meta and isError kept", got)
	}
	if len(big.Content) != 1 || len(firstText(big)) != 1500 {
		t.Error("the original result was changed")
	}
	if w := logs.all(); len(w) != 1 || w[0].attrs["tool"] != "echo" {
		t.Errorf("warnings = %+v, want one that names the tool", w)
	}
}

func TestResponseLimitingJoinsTextBlocksAndDropsTheRest(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 120, TruncationSuffix: "[cut]"})
	big := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: "one"}, &mcp.ImageContent{Data: []byte("img"), MIMEType: "image/png"}, &mcp.TextContent{Text: strings.Repeat("x", 300)}},
		StructuredContent: map[string]any{"a": 1},
	}

	res, _ := callThrough(t, m, "echo", big)

	got := toolResult(t, res)
	text := firstText(res)
	if !strings.HasPrefix(text, "one\n\nxxx") || !strings.HasSuffix(text, "[cut]") || got.StructuredContent != nil {
		t.Errorf("result = %+v", got)
	}
}

func TestResponseLimitingUsesTheJSONWhenThereIsNoText(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 150, TruncationSuffix: "[cut]"})
	big := &mcp.CallToolResult{StructuredContent: map[string]any{"data": strings.Repeat("y", 400)}}

	res, _ := callThrough(t, m, "echo", big)

	text := firstText(res)
	if !strings.HasPrefix(text, `{"content":null,"structuredContent":{"data":"yyy`) || !strings.HasSuffix(text, "[cut]") {
		t.Errorf("text = %q", text)
	}
}

func TestResponseLimitingKeepsMultibyteCharactersWhole(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 100, TruncationSuffix: "!"})

	res, _ := callThrough(t, m, "echo", textResult(strings.Repeat("é", 200)))

	text := firstText(res)
	if strings.Contains(text, "�") || !strings.HasSuffix(text, "é!") {
		t.Errorf("text = %q", text)
	}
}

func TestResponseLimitingReturnsTheSuffixWhenNothingElseFits(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 5})

	res, _ := callThrough(t, m, "echo", textResult("long enough to be cut"))

	if got := firstText(res); got != "\n\n[Response truncated due to size limit]" {
		t.Errorf("text = %q, want only the suffix", got)
	}
}

func TestResponseLimitingOnlyLimitsTheToolsItNames(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 100, Tools: []string{"limited"}})
	big := textResult(strings.Repeat("x", 500))

	unlimited, _ := callThrough(t, m, "other", big)
	limited, _ := callThrough(t, m, "limited", big)

	if unlimited != big || limited == big {
		t.Errorf("unlimited = %p, limited = %p, original = %p", unlimited, limited, big)
	}
}

func TestResponseLimitingLeavesResultsThatAreNotToolResultsAlone(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 10})
	task := &taskResult{Task: map[string]string{"taskId": "t1"}}
	asking := &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"a": nil}, Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 100)}}}
	resumed := &mcp.CallToolResult{RequestState: "state", Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 100)}}}

	for name, res := range map[string]mcp.Result{"task": task, "input request": asking, "request state": resumed} {
		got, err := callThrough(t, m, "echo", res)
		if err != nil || got != res {
			t.Errorf("%s: got %v, %v, want the result untouched", name, got, err)
		}
	}
}

func TestResponseLimitingLeavesAResultItCannotMeasureAlone(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 10})
	odd := &mcp.CallToolResult{StructuredContent: make(chan int)}

	got, err := callThrough(t, m, "echo", odd)

	if err != nil || got != odd {
		t.Errorf("got %v, %v, want the result untouched", got, err)
	}
}

func TestResponseLimitingPassesAnErrorOn(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger})

	_, err := m.OnCallTool(t.Context(), request("echo", ""), func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return nil, errSecret
	})

	if !errors.Is(err, errSecret) {
		t.Errorf("got %v", err)
	}
}

func TestResponseLimitingHidesTheOutputSchemasOfLimitedTools(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	c := connect(t, nil, middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{
		Logger: logger,
		Tools:  []string{"structured"},
	}))

	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "structured" && tool.OutputSchema != nil {
			t.Error("the limited tool still has an output schema")
		}
	}
}

func TestResponseLimitingKeepsTheOutputSchemasOfOtherTools(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	c := connect(t, nil, middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{
		Logger: logger,
		Tools:  []string{"echo"},
	}))

	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "structured" && tool.OutputSchema == nil {
			t.Error("a tool the middleware does not limit lost its output schema")
		}
	}
}

func TestResponseLimitingLeavesToolsWithoutOutputSchemasAlone(t *testing.T) {
	t.Parallel()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{})
	s := fastmcp.New("raw", fastmcp.WithMiddleware(m))
	fastmcp.AddTool(s, "raw", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("ok")}}, nil
	})

	tools, err := connectTo(t, s).ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "raw" || tools[0].OutputSchema != nil {
		t.Fatalf("got %+v", tools)
	}
}

func TestResponseLimitingDoesNotChangeTheListItGets(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger})
	schema := map[string]any{"type": "object"}
	shared := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "a", OutputSchema: schema}, {Name: "b"}}}

	res, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return shared, nil
	})

	if err != nil || res == shared || res.Tools[0].OutputSchema != nil || res.Tools[1] != shared.Tools[1] {
		t.Errorf("got %+v, %v", res, err)
	}
	if shared.Tools[0].OutputSchema == nil || len(shared.Tools) != 2 {
		t.Error("the shared list was changed")
	}
}

func TestResponseLimitingPassesAListErrorOn(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger})

	_, err := m.OnListTools(t.Context(), &mcp.ListToolsRequest{}, func(context.Context, *mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
		return nil, errSecret
	})

	if !errors.Is(err, errSecret) {
		t.Errorf("got %v", err)
	}
}

func TestResponseLimitingTruncatesThroughTheServer(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	c := connect(t, nil, middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Logger: logger, MaxSize: 300}))

	res, err := c.CallTool(t.Context(), "text", map[string]any{"length": 5000})
	if err != nil {
		t.Fatal(err)
	}
	if text := firstText(res); len(text) > 300 || !strings.HasSuffix(text, "size limit]") {
		t.Errorf("text = %q", text)
	}
}

func TestNewResponseLimitingMiddlewarePanicsOnANegativeSize(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("did not panic")
		}
	}()
	middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{MaxSize: -1})
}

// toolResult returns res as a tool result, and fails the test when it is
// another type.
func toolResult(t *testing.T, res mcp.Result) *mcp.CallToolResult {
	t.Helper()
	result, ok := res.(*mcp.CallToolResult)
	if !ok {
		t.Fatalf("got a %T, want a *mcp.CallToolResult", res)
	}
	return result
}
