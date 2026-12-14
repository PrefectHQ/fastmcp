package fastmcp_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type traceKey struct{}

type roundMiddleware struct{ fastmcp.BaseMiddleware }

func (roundMiddleware) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next fastmcp.CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	value, _ := fastmcp.State[string](ctx, "round")
	if err := fastmcp.SetState(ctx, "round", "middleware"); err != nil {
		return nil, err
	}
	res, err := next(ctx, req)
	if err == nil {
		res.Resources[0].Description = value
	}
	return res, err
}

type roundProvider struct{ fastmcp.BaseProvider }

func (roundProvider) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	value, _ := fastmcp.State[string](ctx, "round")
	res := &mcp.Resource{URI: "app://trace", Name: fmt.Sprintf("%s/%v", value, ctx.Value(traceKey{}))}
	return []*mcp.Resource{res}, fastmcp.SetState(ctx, "round", "provider")
}

func TestNestedMiddlewareAndProvidersShareOnlyTheirOwnRoundState(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("state", quiet(), withTestStateKey(), fastmcp.WithMiddleware(roundMiddleware{}))
	s.AddProvider(roundProvider{})
	fastmcp.AddTool(s, "outer", func(ctx context.Context, _ struct{}) (string, error) {
		if err := fastmcp.SetState(ctx, "round", "outer"); err != nil {
			return "", err
		}
		resources, err := fastmcp.ListResources(context.WithValue(ctx, traceKey{}, "trace"))
		if err != nil {
			return "", err
		}
		after, _ := fastmcp.State[string](ctx, "round")
		return fmt.Sprintf("%q %s %s", resources[0].Description, resources[0].Name, after), nil
	})
	got := textOf(t, callTool(t, connect(t, s), "outer", nil))
	if got != `"" middleware/trace outer` {
		t.Fatalf("middleware, provider and caller saw %s", got)
	}
}
