package fastmcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type whoArgs struct {
	Who string `json:"who"`
}

func TestMaskingKeepsTheSDKsOwnProtocolErrors(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("masked", fastmcp.WithMaskErrorDetails())
	fastmcp.AddPrompt(s, "greet", func(_ context.Context, a whoArgs) (string, error) { return "hi " + a.Who, nil })

	_, err := connect(t, s).GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "greet"})

	if got := outcome(nil, err); got != `-32602 invalid params: missing required argument "who" for prompt "greet"` {
		t.Fatalf("got %q", got)
	}
}

// typedNilList answers tools/list from OnMessage with a nil
// *mcp.ListToolsResult.
type typedNilList struct{ fastmcp.BaseMiddleware }

func (typedNilList) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "tools/list" {
		var none *mcp.ListToolsResult
		return none, nil
	}
	return next(ctx, method, req)
}

func TestATypedNilListFromAGenericHookIsAnInternalError(t *testing.T) {
	t.Parallel()
	cs := connect(t, newStocked(fastmcp.WithMiddleware(typedNilList{})))

	_, err := cs.ListTools(t.Context(), nil)

	if got := outcome(nil, err); got != "-32603 fastmcp: middleware returned no result for tools/list" {
		t.Fatalf("got %q", got)
	}
}

// cachedList answers tools/list with a copy of one result, whose Tools
// slice every copy shares.
type cachedList struct {
	fastmcp.BaseMiddleware
	cached *mcp.ListToolsResult
}

func (m cachedList) OnListTools(context.Context, *mcp.ListToolsRequest, fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	c := *m.cached
	return &c, nil
}

func toolNames(tools []*mcp.Tool) []string {
	names := []string{}
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestPagingLeavesTheListMiddlewareReturnedAsItWas(t *testing.T) {
	t.Parallel()
	var tools []*mcp.Tool
	for _, name := range []string{"c", "a", "b"} {
		tools = append(tools, &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}})
	}
	m := cachedList{cached: &mcp.ListToolsResult{Tools: tools}}
	cs := connect(t, fastmcp.New("cached", fastmcp.WithMiddleware(m), fastmcp.WithPageSize(2)))

	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got, cached := toolNames(res.Tools), toolNames(m.cached.Tools)
	if !slices.Equal(got, []string{"a", "b"}) || !slices.Equal(cached, []string{"c", "a", "b"}) || len(m.cached.Tools) != 3 {
		t.Fatalf("the client got %q, and the cached list is now %q", got, cached)
	}
}

// emptyList answers tools/list with a result that has no Tools slice.
type emptyList struct{ fastmcp.BaseMiddleware }

func (emptyList) OnListTools(context.Context, *mcp.ListToolsRequest, fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	return &mcp.ListToolsResult{}, nil
}

// connectOverHTTP connects to s over streamable HTTP and returns the
// session and every response body the client read.
func connectOverHTTP(t *testing.T, s *fastmcp.Server) (*mcp.ClientSession, *bodyTee) {
	t.Helper()
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	tee := &bodyTee{base: ownTransport(t)}
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: web.URL, HTTPClient: &http.Client{Transport: tee}}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, tee
}

func TestAnEmptyListFromMiddlewareIsAnArray(t *testing.T) {
	t.Parallel()
	cs, tee := connectOverHTTP(t, newStocked(fastmcp.WithMiddleware(emptyList{})))

	_, err := cs.ListTools(t.Context(), nil)

	if err != nil || !strings.Contains(tee.String(), `"tools":[]`) {
		t.Fatalf("got %s, %v", tee.String(), err)
	}
}
