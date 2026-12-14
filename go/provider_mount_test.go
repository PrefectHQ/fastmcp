package fastmcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type cityArgs struct {
	City string `json:"city"`
}

type forecastParams struct {
	City string `json:"city"`
}

// weatherServer returns a server with a tool, a resource, a template, and
// a prompt.
func weatherServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("weather", opts...)
	fastmcp.AddTool(s, "forecast", func(_ context.Context, a cityArgs) (string, error) { return "Sunny in " + a.City, nil })
	fastmcp.AddResource(s, "data://cities", returns("London, Paris", nil))
	fastmcp.AddResourceTemplate(s, "data://cities/{city}", func(_ context.Context, p forecastParams) (string, error) {
		return "About " + p.City, nil
	})
	fastmcp.AddPrompt(s, "brief", func(_ context.Context, a cityArgs) (string, error) { return "Brief " + a.City, nil })
	return s
}

// listedNames returns the names of the tools, resources, templates, and
// prompts a server lists, each list in order.
func listedNames(t *testing.T, s *fastmcp.Server) [][]string {
	t.Helper()
	cs := connect(t, s)
	ctx := t.Context()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names [4][]string
	for _, x := range tools.Tools {
		names[0] = append(names[0], x.Name)
	}
	for _, x := range resources.Resources {
		names[1] = append(names[1], x.URI)
	}
	for _, x := range templates.ResourceTemplates {
		names[2] = append(names[2], x.URITemplate)
	}
	for _, x := range prompts.Prompts {
		names[3] = append(names[3], x.Name)
	}
	return names[:]
}

func TestMountListsTheComponentsOfTheChildInItsNamespace(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []fastmcp.ProviderOption
		want [][]string
	}{
		"no namespace": {nil, [][]string{
			{"forecast"}, {"data://cities"}, {"data://cities/{city}"}, {"brief"},
		}},
		"namespace": {[]fastmcp.ProviderOption{fastmcp.WithNamespace("weather")}, [][]string{
			{"weather_forecast"}, {"data://weather/cities"}, {"data://weather/cities/{city}"}, {"weather_brief"},
		}},
		"tool names then namespace": {
			[]fastmcp.ProviderOption{fastmcp.WithNamespace("w"), fastmcp.WithToolNames(map[string]string{"forecast": "outlook"})},
			[][]string{{"w_outlook"}, {"data://w/cities"}, {"data://w/cities/{city}"}, {"w_brief"}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			main := fastmcp.New("main")
			main.Mount(weatherServer(), c.opts...)

			if got := listedNames(t, main); !slices.EqualFunc(got, c.want, slices.Equal) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestMountServesTheComponentsOfTheChildInItsNamespace(t *testing.T) {
	t.Parallel()
	main := fastmcp.New("main")
	main.Mount(weatherServer(), fastmcp.WithNamespace("weather"))
	cs := connect(t, main)

	tool := resultJSON(t, callTool(t, cs, "weather_forecast", map[string]any{"city": "Oslo"}))
	fixed := readContents(t, main, "data://weather/cities")
	templated := readContents(t, main, "data://weather/cities/Rome")
	prompt, err := getPrompt(t, main, "weather_brief", map[string]string{"city": "Lima"})

	if tool != `{"content":[{"type":"text","text":"Sunny in Oslo"}],"structuredContent":{"result":"Sunny in Oslo"}}` {
		t.Fatalf("tool %s", tool)
	}
	if fixed.Text != "London, Paris" || fixed.URI != "data://weather/cities" {
		t.Fatalf("resource %+v", fixed)
	}
	if templated.Text != "About Rome" || templated.URI != "data://weather/cities/Rome" {
		t.Fatalf("template %+v", templated)
	}
	if got := promptText(t, prompt, err); got != "user: Brief Lima" {
		t.Fatalf("prompt %q", got)
	}
}

func TestMountedNamesOutsideTheNamespaceAreUnknown(t *testing.T) {
	t.Parallel()
	main := fastmcp.New("main")
	main.Mount(weatherServer(), fastmcp.WithNamespace("weather"), fastmcp.WithToolNames(map[string]string{"forecast": "outlook"}))
	cs := connect(t, main)
	ctx := t.Context()

	_, toolErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "forecast", Arguments: map[string]any{"city": "x"}})
	_, oldNameErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "weather_forecast", Arguments: map[string]any{"city": "x"}})
	_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://cities"})
	_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "brief", Arguments: map[string]string{"city": "x"}})

	for _, err := range []error{toolErr, oldNameErr, readErr, promptErr} {
		if err == nil {
			t.Fatal("a name outside the namespace was served")
		}
	}
}

func TestServerComponentsWinOverAMountWithoutNamespace(t *testing.T) {
	t.Parallel()
	main := fastmcp.New("main")
	fastmcp.AddTool(main, "forecast", says[cityArgs]("main"))
	main.Mount(weatherServer())

	got := resultJSON(t, callTool(t, connect(t, main), "forecast", map[string]any{"city": "x"}))

	if got != `{"content":[{"type":"text","text":"main"}],"structuredContent":{"result":"main"}}` {
		t.Fatalf("got %s", got)
	}
}

func TestToolAddedToTheChildAfterServingIsListedWithListChanged(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	main := fastmcp.New("main")
	main.Mount(child, fastmcp.WithNamespace("dyn"))
	cs, got := listening(t, main)

	fastmcp.AddTool(child, "later", says[struct{}]("added later"))

	if event := <-got; event != "tools" {
		t.Fatalf("got %q", event)
	}
	if res := resultJSON(t, callTool(t, cs, "dyn_later", nil)); res != `{"content":[{"type":"text","text":"added later"}],"structuredContent":{"result":"added later"}}` {
		t.Fatalf("got %s", res)
	}
}

func TestChangesReachEveryServerAboveAMount(t *testing.T) {
	t.Parallel()
	leaf := fastmcp.New("leaf")
	middle := fastmcp.New("middle")
	middle.Mount(leaf, fastmcp.WithNamespace("leaf"))
	top := fastmcp.New("top")
	top.Mount(middle, fastmcp.WithNamespace("middle"))
	top.Mount(middle, fastmcp.WithNamespace("again"))
	_, got := listening(t, top)

	leaf.NotifyPromptsChanged()

	if event := <-got; event != "prompts" {
		t.Fatalf("got %q", event)
	}
	if names := listedNames(t, top); len(names[0]) != 0 {
		t.Fatalf("tools %q", names[0])
	}
}

func TestMountRunsTheMiddlewareOfTheChildInsideThatOfTheParent(t *testing.T) {
	t.Parallel()
	j := &journal{}
	main := fastmcp.New("main", fastmcp.WithMiddleware(recordingMiddleware{name: "parent", journal: j}))
	main.Mount(weatherServer(fastmcp.WithMiddleware(recordingMiddleware{name: "child", journal: j})),
		fastmcp.WithNamespace("w"))
	cs := connect(t, main)

	callTool(t, cs, "w_forecast", map[string]any{"city": "x"})

	got := slices.DeleteFunc(j.list(), func(e string) bool { return !strings.Contains(e, "message tools/") })
	if want := []string{"parent message tools/call", "child message tools/call"}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

// secretHidingMiddleware hides the tool named secret from tools/list.
type secretHidingMiddleware struct{ fastmcp.BaseMiddleware }

func (secretHidingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest,
	next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult],
) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Tools = slices.DeleteFunc(res.Tools, func(t *mcp.Tool) bool { return t.Name == "secret" })
	return res, nil
}

func TestListMiddlewareOfTheChildFiltersWhatTheParentLists(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child", fastmcp.WithMiddleware(secretHidingMiddleware{}))
	fastmcp.AddTool(child, "secret", says[struct{}]("s"))
	fastmcp.AddTool(child, "open", says[struct{}]("o"))
	main := fastmcp.New("main")
	main.Mount(child)

	if names := listedNames(t, main); !slices.Equal(names[0], []string{"open"}) {
		t.Fatalf("tools %q", names[0])
	}
}

// lookupFrom returns a tool handler whose result is the name of the tool
// that LookupTool finds for name, from inside the tool's request.
func lookupFrom(name string) func(context.Context, struct{}) (string, error) {
	return func(ctx context.Context, _ struct{}) (string, error) {
		tool, ok := fastmcp.LookupTool(ctx, name)
		if !ok {
			return "not found", nil
		}
		return tool.Name, nil
	}
}

func TestLookupsInsideAMountedServerFindItsOwnComponents(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "who", lookupFrom("who"))
	main := fastmcp.New("main")
	main.Mount(child, fastmcp.WithNamespace("c"))

	got := resultJSON(t, callTool(t, connect(t, main), "c_who", nil))

	if got != `{"content":[{"type":"text","text":"who"}],"structuredContent":{"result":"who"}}` {
		t.Fatalf("got %s", got)
	}
}

func TestMountedHandlersSeeTheClientsRequest(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "client", func(ctx context.Context, _ struct{}) (string, error) {
		caps := fastmcp.ClientCapabilities(ctx)
		return strings.Join(slices.Sorted(func(yield func(string) bool) {
			for name := range caps.Extensions {
				if !yield(name) {
					return
				}
			}
		}), ","), nil
	})
	main := fastmcp.New("main")
	main.Mount(child)
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{Extensions: map[string]any{"com.example/x": map[string]any{}}},
	})
	cs, err := c.Connect(t.Context(), main.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	got := resultJSON(t, callTool(t, cs, "client", nil))

	if got != `{"content":[{"type":"text","text":"com.example/x"}],"structuredContent":{"result":"com.example/x"}}` {
		t.Fatalf("got %s", got)
	}
}

var errBoom = errors.New("disk on fire")

func TestAMaskingChildMasksItsErrorsThroughAParentThatDoesNot(t *testing.T) {
	t.Parallel()
	masked := []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}
	cases := map[string]struct {
		child []fastmcp.ServerOption
		err   error
		want  string
	}{
		"child masks":          {masked, errBoom, "Error calling tool 'fail'"},
		"child shows":          {nil, errBoom, "Error calling tool 'fail': disk on fire"},
		"child shows an Error": {masked, fastmcp.Errorf("bad city"), "bad city"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := fastmcp.New("child", c.child...)
			fastmcp.AddTool(child, "fail", func(context.Context, struct{}) (string, error) { return "", c.err })
			main := fastmcp.New("main")
			main.Mount(child)

			res := callTool(t, connect(t, main), "fail", nil)

			text, _ := res.Content[0].(*mcp.TextContent)
			if !res.IsError || text.Text != c.want {
				t.Fatalf("got %+v", res.Content[0])
			}
		})
	}
}

func TestMountPanicsOnALoop(t *testing.T) {
	t.Parallel()
	a := fastmcp.New("a")
	b := fastmcp.New("b")
	a.Mount(b)
	cases := map[string]func(){
		"itself":         func() { a.Mount(a) },
		"its own parent": func() { b.Mount(a, fastmcp.WithNamespace("a")) },
	}
	for name, mount := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if msg := panicMessage(mount); msg == "" {
				t.Fatal("no panic")
			}
		})
	}
}

// lifespanProvider records its starts and stops.
type lifespanProvider struct {
	fastmcp.BaseProvider
	events chan string
}

func (p lifespanProvider) Start(context.Context) error { p.events <- "start"; return nil }

func (p lifespanProvider) Stop(context.Context) error { p.events <- "stop"; return nil }

func TestAChildMountedTwiceStartsWithTheFirstAndStopsWithTheLast(t *testing.T) {
	t.Parallel()
	events := make(chan string, 8)
	child := fastmcp.New("child")
	child.AddProvider(lifespanProvider{events: events})
	first, second := fastmcp.New("first"), fastmcp.New("second")
	first.Mount(child)
	second.Mount(child)
	ctx := t.Context()

	for _, step := range []func(context.Context) error{first.Start, second.Start, first.Shutdown, second.Shutdown} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
		events <- "|"
	}
	close(events)

	var got []string
	for e := range events {
		got = append(got, e)
	}
	if want := []string{"start", "|", "|", "|", "stop", "|"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMountedComponentsAskForInputOnEveryTransport(t *testing.T) {
	t.Parallel()
	for _, component := range componentCalls {
		for _, tr := range fastmcptest.Transports() {
			t.Run(component.kind+"/"+tr.Name, func(t *testing.T) {
				t.Parallel()
				main := fastmcp.New("main", withTestStateKey())
				main.Mount(integrationServer())
				c := tr.Connect(t, main, answerAda())

				got, err := component.call(t.Context(), c, "greet")

				if err != nil || got != adaGreeted {
					t.Fatalf("got %q, %v; want %q", got, err, adaGreeted)
				}
			})
		}
	}
}

func TestNamespacedComponentsAskForInput(t *testing.T) {
	t.Parallel()
	cases := map[string]func(ctx context.Context, c *client.Client) (string, error){
		"tool": func(ctx context.Context, c *client.Client) (string, error) {
			return client.CallToolAs[string](ctx, c, "ns_greet", nil)
		},
		"resource": func(ctx context.Context, c *client.Client) (string, error) {
			return readText(ctx, c, "greet://ns/fixed")
		},
		"template": func(ctx context.Context, c *client.Client) (string, error) {
			return readText(ctx, c, "greet://ns/items/7")
		},
		"prompt": func(ctx context.Context, c *client.Client) (string, error) { return renderedPrompt(ctx, c, "ns_greet") },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			main := fastmcp.New("main")
			main.Mount(integrationServer(), fastmcp.WithNamespace("ns"))
			c := fastmcptest.Connect(t, main, answerAda())

			got, err := call(t.Context(), c)

			if err != nil || got != adaGreeted {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}
