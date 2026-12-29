package fastmcp

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestTransformErrorsReadAsWhatTheyWrap(t *testing.T) {
	t.Parallel()
	inner := errors.New("inner")
	cases := map[string]struct {
		err  error
		want string
	}{
		"below":      {&belowError{inner}, "inner"},
		"not served": {&notServedError{name: "x"}, `unknown tool "x"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := c.err.Error(); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestNotServedUnwrapsToTheUnknownToolError(t *testing.T) {
	t.Parallel()
	err := errors.Unwrap(&notServedError{name: "x"})
	if !sdkRefused(err, `unknown tool "x"`) {
		t.Fatalf("got %v", err)
	}
}

func TestAToolCalledOutsideAChainKeepsItsName(t *testing.T) {
	t.Parallel()
	if got := clientToolName(context.Background(), "tool"); got != "tool" {
		t.Fatalf("got %q", got)
	}
}

// oddProvider serves calls of tools it does not list: one that fails, and
// one whose result is not a tool result.
type oddProvider struct{ BaseProvider }

func (oddProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	switch req.Params.Name {
	case "fails":
		return nil, true, errors.New("failed")
	case "odd":
		return &mcp.ListToolsResult{}, true, nil
	}
	return nil, false, nil
}

func TestAScopedCallReportsWhatTheProviderDoes(t *testing.T) {
	t.Parallel()
	scope := &providerScope{
		provider: &transformedProvider{inner: oddProvider{}, transforms: []Transform{BaseTransform{}}},
		req:      &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
	}
	cases := map[string]string{
		"missing": `not found: unknown tool "missing"`,
		"fails":   "failed",
		"odd":     "fastmcp: tools/call returned a *mcp.ListToolsResult, not a *mcp.CallToolResult",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := scope.callTool(context.Background(), &mcp.CallToolParamsRaw{Name: name})
			if err == nil || err.Error() != want {
				t.Fatalf("got %v, want %q", err, want)
			}
		})
	}
}

type scopedStateProvider struct{ BaseProvider }

func (scopedStateProvider) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	return nil, SetState(ctx, "step", "list")
}

func (scopedStateProvider) CallTool(ctx context.Context, _ *mcp.CallToolRequest) (mcp.Result, bool, error) {
	return &mcp.CallToolResult{}, true, SetState(ctx, "step", "call")
}

func TestProviderTransformKeepsItsOwnStateAcrossNestedCalls(t *testing.T) {
	t.Parallel()
	scope := &providerScope{
		provider: &transformedProvider{inner: scopedStateProvider{}, transforms: []Transform{BaseTransform{}}},
		req:      &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
	}
	ctx := context.WithValue(withRequest(t.Context(), &request{}), scopeKey{}, scope)
	if err := SetState(ctx, "step", "outer"); err != nil {
		t.Fatal(err)
	}
	if _, err := ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	listed, _ := State[string](ctx, "step")
	if _, err := CallTool(ctx, "inner", nil); err != nil {
		t.Fatal(err)
	}
	called, _ := State[string](ctx, "step")
	if listed != "outer" || called != "outer" {
		t.Fatalf("state after list %q, after call %q", listed, called)
	}
}
