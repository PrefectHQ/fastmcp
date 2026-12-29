package fastmcp

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// addLayer adds a layer that works on the SDK's requests and results, which
// a [Middleware] does not see.
func addLayer(s *Server, wrap dispatchWrapper) {
	s.middleware = append(s.middleware, wrap)
}

func TestMiddlewareRunsFirstAddedFirst(t *testing.T) {
	t.Parallel()
	s := New("chain")
	var mu sync.Mutex
	var order []string
	layer := func(name string) dispatchWrapper {
		return func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					mu.Lock()
					order = append(order, name)
					mu.Unlock()
				}
				return next(ctx, method, req)
			}
		}
	}
	addLayer(s, layer("first"))
	addLayer(s, layer("second"))

	if _, err := connectInternal(t, s, nil).ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"first", "second"}; !slices.Equal(order, want) {
		t.Fatalf("got %q", order)
	}
}

func TestAListFailsWhenTheSDKListFails(t *testing.T) {
	t.Parallel()
	failed := &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "registry unavailable"}
	failing := func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, failed }

	_, err := toolLister.list(t.Context(), New("s"), &mcp.ListToolsRequest{}, failing)

	if err != failed { //nolint:errorlint // the same error value must come back
		t.Fatalf("got %v", err)
	}
}

// toolNames returns the names of the tools on every page of s's tools list.
func toolNames(t *testing.T, s *Server) [][]string {
	t.Helper()
	cs := connectInternal(t, s, nil)
	var pages [][]string
	for cursor := ""; ; {
		res, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		page := []string{}
		for _, tool := range res.Tools {
			page = append(page, tool.Name)
		}
		pages = append(pages, page)
		if cursor = res.NextCursor; cursor == "" {
			return pages
		}
	}
}

// listEditor is a middleware layer that edits every tools list.
func listEditor(edit func([]*mcp.Tool) []*mcp.Tool) dispatchWrapper {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if list, ok := res.(*mcp.ListToolsResult); ok {
				list.Tools = edit(list.Tools)
			}
			return res, err
		}
	}
}

func TestListMiddlewareEditsTheWholeListBeforePaging(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit func([]*mcp.Tool) []*mcp.Tool
		want [][]string
	}{
		"inject": {
			func(tools []*mcp.Tool) []*mcp.Tool {
				return append(tools, &mcp.Tool{Name: "aa", InputSchema: map[string]any{"type": "object"}})
			},
			[][]string{{"a", "aa"}, {"b", "c"}, {"d"}},
		},
		"filter": {
			func(tools []*mcp.Tool) []*mcp.Tool {
				return slices.DeleteFunc(tools, func(t *mcp.Tool) bool { return t.Name != "d" })
			},
			[][]string{{"d"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := New("edited", WithPageSize(2))
			for _, n := range []string{"a", "b", "c", "d"} {
				AddTool(s, n, func(context.Context, struct{}) (string, error) { return "", nil })
			}
			addLayer(s, listEditor(tc.edit))

			if got := toolNames(t, s); !slices.EqualFunc(got, tc.want, slices.Equal) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAListResultOfAnotherTypePassesThroughUnpaged(t *testing.T) {
	t.Parallel()
	s := New("replaced")
	other := &mcp.ListPromptsResult{}
	addLayer(s, func(mcp.MethodHandler) mcp.MethodHandler {
		return func(context.Context, string, mcp.Request) (mcp.Result, error) { return other, nil }
	})

	got, err := s.dispatch(nil)(t.Context(), "tools/list", &mcp.ListToolsRequest{})

	if err != nil || got != other {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestAnEmptyKeyDoesNotEndPaging(t *testing.T) {
	t.Parallel()
	id := func(s string) string { return s }
	var pages [][]string
	for cursor := ""; ; {
		page, next, err := pageOf([]string{"", "a", "b"}, id, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, page)
		if cursor = next; cursor == "" {
			break
		}
	}

	if want := [][]string{{""}, {"a"}, {"b"}}; !slices.EqualFunc(pages, want, slices.Equal) {
		t.Fatalf("got %q", pages)
	}
}

// lockingExtension calls back into its server while the server registers
// it, as an extension that adds a provider for itself might.
type lockingExtension struct {
	BaseExtension
	server *Server
}

func (lockingExtension) Identifier() string { return "com.example/locking" }

func (e lockingExtension) Methods() []Method {
	e.server.AddProvider(BaseProvider{})
	return nil
}

func TestRegisteringAnExtensionDoesNotHoldTheServerLockOverItsCode(t *testing.T) {
	t.Parallel()
	s := New("locking")

	s.addExtension(lockingExtension{server: s})

	if len(s.providers) != 1 {
		t.Fatal("the extension's provider is missing")
	}
}
