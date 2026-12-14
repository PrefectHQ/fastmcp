package fastmcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// stubbingMiddleware answers every request for one of its methods with
// its result and error, and passes the rest on.
type stubbingMiddleware struct {
	fastmcp.BaseMiddleware
	methods []string
	res     mcp.Result
	err     error
}

func (m stubbingMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	for _, answered := range m.methods {
		if method == answered {
			return m.res, m.err
		}
	}
	return next(ctx, method, req)
}

var listMethods = []string{"tools/list", "resources/list", "resources/templates/list", "prompts/list"}

func TestAParentListsWithoutAChildWhoseListFails(t *testing.T) {
	t.Parallel()
	cases := map[string]stubbingMiddleware{
		"error":             {methods: listMethods, err: errBoom},
		"wrong result type": {methods: listMethods, res: &mcp.CallToolResult{}},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			main := fastmcp.New("main")
			fastmcp.AddTool(main, "local", func(context.Context, struct{}) (string, error) { return "", nil })
			main.Mount(weatherServer(fastmcp.WithMiddleware(m)))

			names := listedNames(t, main)

			if len(names[0]) != 1 || len(names[1])+len(names[2])+len(names[3]) != 0 {
				t.Fatalf("listed %q", names)
			}
		})
	}
}

func TestAFailedReadOrPromptInAChildReachesTheClient(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		child stubbingMiddleware
		want  string
	}{
		"error":             {stubbingMiddleware{err: errBoom}, "disk on fire"},
		"wrong result type": {stubbingMiddleware{res: &mcp.CallToolResult{}}, "returned a *mcp.CallToolResult"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.child.methods = []string{"resources/read", "prompts/get"}
			main := fastmcp.New("main")
			main.Mount(weatherServer(fastmcp.WithMiddleware(c.child)))
			cs := connect(t, main)
			ctx := t.Context()

			_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://cities"})
			_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "brief", Arguments: map[string]string{"city": "x"}})

			if readErr == nil || promptErr == nil ||
				!strings.Contains(readErr.Error(), c.want) || !strings.Contains(promptErr.Error(), c.want) {
				t.Fatalf("read %v, prompt %v", readErr, promptErr)
			}
		})
	}
}

func TestReadErrorsOfAMaskingChildReachTheClientAsItWouldSendThem(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err  error
		want string
	}{
		"protocol error": {&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "bad uri"}, "bad uri"},
		"not found":      {fastmcp.ErrNotFound, "not found"},
		"plain error":    {errBoom, "Internal server error"},
		"an Error":       {fastmcp.Errorf("no such city"), "no such city"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := weatherServer(fastmcp.WithMaskErrorDetails(),
				fastmcp.WithMiddleware(stubbingMiddleware{methods: []string{"resources/read"}, err: c.err}))
			main := fastmcp.New("main")
			main.Mount(child)

			_, err := connect(t, main).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "data://cities"})

			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "disk on fire") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAMountedChildThatFailsToStartFailsTheParentsStart(t *testing.T) {
	t.Parallel()
	var j journal
	child := fastmcp.New("child")
	child.AddProvider(recordingProvider{name: "p", journal: &j, startErr: errRefused})
	main := fastmcp.New("main")
	main.Mount(child)

	err := main.Start(t.Context())

	if !errors.Is(err, errRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestAServerMountedTwiceBelowIsNoLoop(t *testing.T) {
	t.Parallel()
	middle := fastmcp.New("middle")
	middle.Mount(weatherServer(), fastmcp.WithNamespace("a"))
	middle.Mount(weatherServer(), fastmcp.WithNamespace("b"))
	leaf := weatherServer()
	middle.Mount(leaf, fastmcp.WithNamespace("c"))
	middle.Mount(leaf, fastmcp.WithNamespace("d"))
	main := fastmcp.New("main")

	main.Mount(middle)

	if names := listedNames(t, main); len(names[0]) != 4 {
		t.Fatalf("tools %q", names[0])
	}
}

func TestNamesNoMountedChildServesGetTheUsualErrors(t *testing.T) {
	t.Parallel()
	main := fastmcp.New("main")
	main.Mount(weatherServer())
	cs := connect(t, main)
	cases := map[string]struct {
		call func(context.Context) error
		want string
	}{
		"tool": {func(ctx context.Context) error {
			_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "nope"})
			return err
		}, `unknown tool "nope"`},
		"resource": {func(ctx context.Context) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://nope/x/y"})
			return err
		}, "Resource not found"},
		"prompt": {func(ctx context.Context) error {
			_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "nope"})
			return err
		}, `unknown prompt "nope"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := c.call(t.Context()); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAMaskedErrorNamesTheComponentAtTheServerThatMasks(t *testing.T) {
	t.Parallel()
	masked := []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}
	cases := map[string]struct {
		parent, child  []fastmcp.ServerOption
		tool, resource string
	}{
		"the child masks":  {nil, masked, "Error calling tool 'fail'", "Error reading resource 'data://broken'"},
		"both mask":        {masked, masked, "Error calling tool 'fail'", "Error reading resource 'data://broken'"},
		"the parent masks": {masked, nil, "Error calling tool 'w_fail'", "Error reading resource 'data://w/broken'"},
		"neither masks":    {nil, nil, "Error calling tool 'fail': disk on fire", "disk on fire"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := fastmcp.New("child", c.child...)
			fastmcp.AddTool(child, "fail", func(context.Context, struct{}) (string, error) { return "", errBoom })
			fastmcp.AddResource(child, "data://broken", returns("", errBoom))
			parent := fastmcp.New("parent", c.parent...)
			parent.Mount(child, fastmcp.WithNamespace("w"))
			cs := connect(t, parent)

			res := callTool(t, cs, "w_fail", nil)
			_, readErr := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "data://w/broken"})

			text, _ := res.Content[0].(*mcp.TextContent)
			if text.Text != c.tool || readErr == nil ||
				!strings.Contains(readErr.Error(), c.resource) {
				t.Fatalf("tool %q, read %v", text.Text, readErr)
			}
		})
	}
}
