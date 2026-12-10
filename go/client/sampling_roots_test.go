//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// asksTool returns a tool that sends request as its input request and
// reports the response with describe.
func asksTool(request mcp.InputRequest, describe func(mcp.InputResponse) string) mcp.ToolHandler {
	return func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		answer, ok := req.Params.InputResponses["ask"]
		if !ok {
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"ask": request}}, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: describe(answer)}}}, nil
	}
}

func sampleRequest() *mcp.CreateMessageParams {
	return &mcp.CreateMessageParams{
		MaxTokens: 10,
		Messages:  []*mcp.SamplingMessage{{Role: "user", Content: &mcp.TextContent{Text: "Say hi"}}},
	}
}

// describeSample reports the model of a sampling answer, and its text when
// the answer has one block.
func describeSample(r mcp.InputResponse) string {
	switch m := r.(type) {
	case *mcp.CreateMessageResult:
		return m.Model + ": " + textOf(m.Content)
	case *mcp.CreateMessageWithToolsResult:
		return m.Model + ": " + textOf(m.Content[0])
	}
	return "unexpected response"
}

func sampleAnswer(_ context.Context, req *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
	text := textOf(req.Params.Messages[0].Content)
	return &mcp.CreateMessageResult{Model: "stub", Role: "assistant", Content: &mcp.TextContent{Text: "reply to " + text}}, nil
}

func sampleAnswerWithTools(context.Context, *mcp.CreateMessageWithToolsRequest) (*mcp.CreateMessageWithToolsResult, error) {
	return &mcp.CreateMessageWithToolsResult{Model: "stub-tools", Role: "assistant", Content: []mcp.Content{&mcp.TextContent{Text: "tools reply"}}}, nil
}

func TestSamplingHandlerAnswersInputRequests(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("sampler")
	addTool(s, "ask", asksTool(sampleRequest(), describeSample))
	c := connect(t, s, client.WithSampling(sampleAnswer))

	got, err := client.CallToolAs[string](t.Context(), c, "ask", nil)

	if err != nil || got != "stub: reply to Say hi" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSamplingToolsHandlerAnswersInputRequests(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("sampler")
	addTool(s, "ask", asksTool(sampleRequest(), describeSample))
	c := connect(t, s, client.WithSamplingTools(sampleAnswerWithTools))

	got, err := client.CallToolAs[string](t.Context(), c, "ask", nil)

	if err != nil || got != "stub-tools: tools reply" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestTheLastSamplingOptionWins(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts []client.Option
		want string
	}{
		{"tools last", []client.Option{client.WithSampling(sampleAnswer), client.WithSamplingTools(sampleAnswerWithTools)}, "stub-tools: tools reply"},
		{"plain last", []client.Option{client.WithSamplingTools(sampleAnswerWithTools), client.WithSampling(sampleAnswer)}, "stub: reply to Say hi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("sampler")
			addTool(s, "ask", asksTool(sampleRequest(), describeSample))
			c := connect(t, s, tc.opts...)

			got, err := client.CallToolAs[string](t.Context(), c, "ask", nil)

			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func rootURIs(r mcp.InputResponse) string {
	var uris []string
	roots, _ := r.(*mcp.ListRootsResult)
	for _, root := range roots.Roots {
		uris = append(uris, root.URI)
	}
	return strings.Join(uris, ",")
}

func TestRootsAreOfferedAndChangeable(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("roots")
	addTool(s, "ask", asksTool(&mcp.ListRootsParams{}, rootURIs))
	c := connect(t, s, client.WithRoots(&mcp.Root{URI: "file:///a", Name: "a"}))
	ctx := t.Context()

	first, firstErr := client.CallToolAs[string](ctx, c, "ask", nil)
	c.AddRoots(&mcp.Root{URI: "file:///b", Name: "b"})
	second, secondErr := client.CallToolAs[string](ctx, c, "ask", nil)
	c.RemoveRoots("file:///a")
	third, thirdErr := client.CallToolAs[string](ctx, c, "ask", nil)

	if firstErr != nil || secondErr != nil || thirdErr != nil {
		t.Fatal(firstErr, secondErr, thirdErr)
	}
	if first != "file:///a" || second != "file:///a,file:///b" || third != "file:///b" {
		t.Fatalf("got %q, %q, %q", first, second, third)
	}
}

func TestRootsCapabilityFollowsTheOption(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts []client.Option
		want string
	}{
		{"with roots", []client.Option{client.WithRoots(&mcp.Root{URI: "file:///a"})}, "roots=true"},
		{"without roots", nil, "roots=false"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("caps")
			addTool(s, "caps", capabilityTool)
			c := connect(t, s, tc.opts...)

			got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)

			if err != nil || !strings.HasPrefix(got, tc.want) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestSamplingToolsCapabilityIsAdvertised(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("caps")
	addTool(s, "caps", func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		caps := req.ClientCapabilities()
		text := "tools=" + boolText(caps.Sampling != nil && caps.Sampling.Tools != nil) //nolint:staticcheck // SA1019: this client still declares sampling
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	})
	c := connect(t, s, client.WithSamplingTools(sampleAnswerWithTools))

	got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)

	if err != nil || got != "tools=true" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// recordMethods makes s record the method of every message it receives.
func recordMethods(s *mcp.Server) func() []string {
	var mu sync.Mutex
	var seen []string
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			mu.Lock()
			seen = append(seen, method)
			mu.Unlock()
			return next(ctx, method, req)
		}
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func TestChangingRootsSendsNoNotification(t *testing.T) {
	t.Parallel()
	s := mcp.NewServer(&mcp.Implementation{Name: "roots", Version: "1"}, nil)
	methods := recordMethods(s)
	c := connectRaw(t, s, client.WithRoots(&mcp.Root{URI: "file:///a"}))

	c.AddRoots(&mcp.Root{URI: "file:///b"})
	c.RemoveRoots("file:///a")
	_, err := c.ListTools(t.Context())

	if err != nil || slices.Contains(methods(), "notifications/roots/list_changed") {
		t.Fatalf("err %v; the server received %v", err, methods())
	}
}

func TestRootsCapabilityHasNoListChanged(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("caps")
	addTool(s, "caps", func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		roots := req.ClientCapabilities().RootsV2
		text := "declared=" + boolText(roots != nil) + " listChanged=" + boolText(roots != nil && roots.ListChanged)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	})
	c := connect(t, s, client.WithRoots())

	got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)

	if err != nil || got != "declared=true listChanged=false" {
		t.Fatalf("got %q, %v", got, err)
	}
}
