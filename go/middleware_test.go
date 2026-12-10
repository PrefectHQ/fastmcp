package fastmcp_test

import (
	"context"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type echoText struct {
	Text string `json:"text,omitempty"`
}

type docName struct {
	Name string `json:"name"`
}

// newStocked returns a server with a tool, a fixed resource, a template,
// and a prompt, and the given options.
func newStocked(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("stocked", append([]fastmcp.ServerOption{withTestStateKey()}, opts...)...)
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoText) (string, error) {
		return "echo " + in.Text, nil
	}, fastmcp.Tags("public"))
	fastmcp.AddResource(s, "file:///readme", func(context.Context) (string, error) { return "read me", nil })
	fastmcp.AddResourceTemplate(s, "file:///docs/{name}", func(_ context.Context, p docName) (string, error) {
		return "doc " + p.Name, nil
	})
	fastmcp.AddPrompt(s, "greet", func(context.Context, struct{}) (string, error) { return "hello", nil })
	return s
}

// recordingMiddleware writes each hook it runs to a journal, prefixed
// with its name, and calls next.
type recordingMiddleware struct {
	fastmcp.BaseMiddleware
	name    string
	journal *journal
}

func (m recordingMiddleware) note(hook string) { m.journal.add(m.name + " " + hook) }

func (m recordingMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	m.note("message " + method)
	return next(ctx, method, req)
}

func (m recordingMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	m.note("request")
	return next(ctx, method, req)
}

func (m recordingMiddleware) OnNotification(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	m.note("notification")
	return next(ctx, method, req)
}

func (m recordingMiddleware) OnDiscover(ctx context.Context, req *fastmcp.DiscoverRequest, next fastmcp.CallNext[*fastmcp.DiscoverRequest, *mcp.DiscoverResult]) (*mcp.DiscoverResult, error) {
	m.note("discover")
	return next(ctx, req)
}

func (m recordingMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	m.note("call tool")
	res, err := next(ctx, req)
	m.note("call tool done")
	return res, err
}

func (m recordingMiddleware) CheckResourceAccess(context.Context, *mcp.ReadResourceRequest) error {
	m.note("check access")
	return nil
}

func (m recordingMiddleware) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	m.note("read resource")
	return next(ctx, req)
}

func (m recordingMiddleware) OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	m.note("get prompt")
	return next(ctx, req)
}

func (m recordingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	m.note("list tools")
	return next(ctx, req)
}

func (m recordingMiddleware) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next fastmcp.CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	m.note("list resources")
	return next(ctx, req)
}

func (m recordingMiddleware) OnListResourceTemplates(ctx context.Context, req *mcp.ListResourceTemplatesRequest, next fastmcp.CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error) {
	m.note("list resource templates")
	return next(ctx, req)
}

func (m recordingMiddleware) OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next fastmcp.CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	m.note("list prompts")
	return next(ctx, req)
}

func (m recordingMiddleware) OnComplete(ctx context.Context, req *mcp.CompleteRequest, next fastmcp.CallNext[*mcp.CompleteRequest, *mcp.CompleteResult]) (*mcp.CompleteResult, error) {
	m.note("complete")
	return next(ctx, req)
}

func TestMiddlewareRunsGeneralHooksFirstAndFirstAddedOutermost(t *testing.T) {
	t.Parallel()
	j := &journal{}
	s := newStocked(fastmcp.WithMiddleware(
		recordingMiddleware{name: "a", journal: j},
		recordingMiddleware{name: "b", journal: j}))
	fastmcp.AddTool(s, "work", func(context.Context, struct{}) (string, error) {
		j.add("tool")
		return "done", nil
	})
	cs := connect(t, s)
	start := len(j.list())

	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "work"}); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"a message tools/call", "a request", "a call tool",
		"b message tools/call", "b request", "b call tool",
		"tool",
		"b call tool done", "a call tool done",
	}
	if got := j.list()[start:]; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestEachMethodReachesItsOwnHook(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		send func(context.Context, *mcp.ClientSession) error
		want []string
	}{
		{"tools/call", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo"})
			return err
		}, []string{"call tool", "call tool done"}},
		{"resources/read", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///readme"})
			return err
		}, []string{"check access", "read resource"}},
		{"prompts/get", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet"})
			return err
		}, []string{"get prompt"}},
		{"tools/list", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListTools(ctx, nil)
			return err
		}, []string{"list tools"}},
		{"resources/list", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListResources(ctx, nil)
			return err
		}, []string{"list resources"}},
		{"resources/templates/list", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListResourceTemplates(ctx, nil)
			return err
		}, []string{"list resource templates"}},
		{"prompts/list", func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ListPrompts(ctx, nil)
			return err
		}, []string{"list prompts"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j := &journal{}
			cs := connect(t, newStocked(fastmcp.WithMiddleware(recordingMiddleware{name: "m", journal: j})))
			start := len(j.list())

			if err := tc.send(t.Context(), cs); err != nil {
				t.Fatal(err)
			}

			want := append([]string{"m message " + tc.name, "m request"}, prefixed("m ", tc.want)...)
			if got := j.list()[start:]; !slices.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func prefixed(prefix string, entries []string) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = prefix + e
	}
	return out
}

func TestDiscoverReachesItsHook(t *testing.T) {
	t.Parallel()
	j := &journal{}

	connect(t, newStocked(fastmcp.WithMiddleware(recordingMiddleware{name: "m", journal: j})))

	want := []string{"m message server/discover", "m request", "m discover"}
	if got := j.list(); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestCompletionReachesItsHook(t *testing.T) {
	t.Parallel()
	j := &journal{}
	cs := connect(t, newStocked(fastmcp.WithMiddleware(recordingMiddleware{name: "m", journal: j})))
	start := len(j.list())

	// The server has no completion handler, so the SDK refuses the
	// request after the middleware has run.
	_, _ = cs.Complete(t.Context(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: "greet"},
		Argument: mcp.CompleteParamsArgument{Name: "x"},
	})

	want := []string{"m message completion/complete", "m request", "m complete"}
	if got := j.list()[start:]; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

// notificationWatcher reports each notification's method on a channel.
type notificationWatcher struct {
	fastmcp.BaseMiddleware
	seen chan string
}

func (m notificationWatcher) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method != "server/discover" {
		m.seen <- "request " + method
	}
	return next(ctx, method, req)
}

func (m notificationWatcher) OnNotification(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	m.seen <- "notification " + method
	return next(ctx, method, req)
}

func TestNotificationsReachOnNotificationNotOnRequest(t *testing.T) {
	t.Parallel()
	watcher := notificationWatcher{seen: make(chan string, 1)}
	cs := connect(t, newStocked(fastmcp.WithMiddleware(watcher)))

	err := cs.NotifyProgress(t.Context(), &mcp.ProgressNotificationParams{ProgressToken: "t", Progress: 1})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-watcher.seen:
		if got != "notification notifications/progress" {
			t.Fatalf("got %q", got)
		}
	case <-t.Context().Done():
		t.Fatal("the notification never reached the middleware")
	}
}

// answeringMiddleware answers every tools/call itself.
type answeringMiddleware struct{ fastmcp.BaseMiddleware }

func (answeringMiddleware) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "from the middleware"}}}, nil
}

func TestAHookAnswersWithoutCallingNext(t *testing.T) {
	t.Parallel()
	j := &journal{}
	s := newStocked(fastmcp.WithMiddleware(answeringMiddleware{}, recordingMiddleware{name: "inner", journal: j}))
	cs := connect(t, s)
	start := len(j.list())

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo"})
	if err != nil {
		t.Fatal(err)
	}

	if got := textOf(t, res); got != "from the middleware" || len(j.list()) != start {
		t.Fatalf("got %q, and the inner middleware saw %q", got, j.list()[start:])
	}
}

// rewritingMiddleware changes requests on the way in and results on the
// way out.
type rewritingMiddleware struct{ fastmcp.BaseMiddleware }

func (rewritingMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	changed := *req
	params := *req.Params
	params.Arguments = []byte(`{"text":"rewritten"}`)
	changed.Params = &params
	return next(ctx, &changed)
}

func (rewritingMiddleware) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Contents[0].Text += " twice"
	return res, nil
}

func (rewritingMiddleware) OnGetPrompt(context.Context, *mcp.GetPromptRequest, fastmcp.CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "replaced"}}}}, nil
}

func (rewritingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Tools = slices.DeleteFunc(res.Tools, func(t *mcp.Tool) bool { return t.Name == "echo" })
	return res, nil
}

func TestHooksChangeRequestsAndResults(t *testing.T) {
	t.Parallel()
	s := newStocked(fastmcp.WithMiddleware(rewritingMiddleware{}))
	fastmcp.AddTool(s, "other", func(context.Context, struct{}) (string, error) { return "", nil })
	cs := connect(t, s)
	ctx := t.Context()

	call, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "original"}})
	if err != nil {
		t.Fatal(err)
	}
	read, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///readme"})
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet"})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	promptText, _ := prompt.Messages[0].Content.(*mcp.TextContent)
	got := []string{textOf(t, call), read.Contents[0].Text, promptText.Text, tools.Tools[0].Name}
	if want := []string{"echo rewritten", "read me twice", "replaced", "other"}; !slices.Equal(got, want) || len(tools.Tools) != 1 {
		t.Fatalf("got %q and %d tools", got, len(tools.Tools))
	}
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatalf("the result has no content: %+v", res)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the first block is a %T", res.Content[0])
	}
	return text.Text
}

// countingLister records how many tools the whole list had and keeps
// only the tools whose names start with "keep".
type countingLister struct {
	fastmcp.BaseMiddleware
	seen chan int
}

func (m countingLister) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	m.seen <- len(res.Tools)
	res.Tools = slices.DeleteFunc(res.Tools, func(t *mcp.Tool) bool { return t.Name[:4] != "keep" })
	return res, nil
}

func TestListHooksSeeTheWholeListAndPagesStayFull(t *testing.T) {
	t.Parallel()
	lister := countingLister{seen: make(chan int, 10)}
	s := fastmcp.New("paged", fastmcp.WithPageSize(2), fastmcp.WithMiddleware(lister))
	for _, name := range []string{"drop-a", "keep-b", "drop-c", "keep-d", "keep-e"} {
		addNoopTool(s, name)
	}
	cs := connect(t, s)

	var pages [][]string
	var cursor string
	for {
		res, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
		pages = append(pages, names)
		if cursor = res.NextCursor; cursor == "" {
			break
		}
	}

	if !jsonEqual(t, pages, [][]string{{"keep-b", "keep-d"}, {"keep-e"}}) || <-lister.seen != 5 {
		t.Fatalf("got pages %q", pages)
	}
}

// refusingAccess refuses every read and records whether OnReadResource
// ran anyway.
type refusingAccess struct {
	fastmcp.BaseMiddleware
	journal *journal
}

func (refusingAccess) CheckResourceAccess(context.Context, *mcp.ReadResourceRequest) error {
	return fastmcp.Errorf("not yours")
}

func (m refusingAccess) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	m.journal.add("read")
	return next(ctx, req)
}

func TestARefusedReadDoesNotReachOnReadResource(t *testing.T) {
	t.Parallel()
	j := &journal{}
	cs := connect(t, newStocked(fastmcp.WithMiddleware(refusingAccess{journal: j})))

	_, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "file:///readme"})

	if err == nil || len(j.list()) != 0 {
		t.Fatalf("got %v, and the journal %q", err, j.list())
	}
}

func TestMiddlewareAddedWhileServingRunsOnLaterRequests(t *testing.T) {
	t.Parallel()
	s := newStocked()
	cs := connect(t, s)

	s.AddMiddleware(answeringMiddleware{})
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo"})
	if err != nil {
		t.Fatal(err)
	}

	if got := textOf(t, res); got != "from the middleware" {
		t.Fatalf("got %q", got)
	}
}

func TestAddMiddlewarePanicsOnNil(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("AddMiddleware(nil) did not panic")
		}
	}()

	fastmcp.New("nil").AddMiddleware(nil)
}

// customMethodWatcher records the custom methods OnRequest sees.
type customMethodWatcher struct {
	fastmcp.BaseMiddleware
	journal *journal
}

func (m customMethodWatcher) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "audit/count" {
		m.journal.add(method)
	}
	return next(ctx, method, req)
}

func TestCustomMethodsRunThroughOnRequest(t *testing.T) {
	t.Parallel()
	j := &journal{}
	s := fastmcp.New("audited", fastmcp.WithExtension(&auditExtension{}), fastmcp.WithMiddleware(customMethodWatcher{journal: j}))
	sdk := mcp.NewClient(&mcp.Implementation{Name: "auditor", Version: "1.0.0"}, nil)
	if err := mcp.AddSendingCustomMethod[*countParams, *countResult](sdk, "audit/count"); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if _, err := mcp.CallCustomMethod[*countParams, *countResult](t.Context(), cs, "audit/count", &countParams{}); err != nil {
		t.Fatal(err)
	}

	if got := j.list(); !slices.Equal(got, []string{"audit/count"}) {
		t.Fatalf("got %q", got)
	}
}
