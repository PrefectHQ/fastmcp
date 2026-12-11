package tasks_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

type regionArgs struct {
	Region string `json:"region" mcpheader:"Region"`
}

// postDeploy sends a tools/call of "deploy" for region us-west1, from a
// client that declares the tasks extension, with the extra headers, and
// returns the HTTP status and body of the answer.
func postDeploy(t *testing.T, s *fastmcp.Server, extra http.Header) string {
	t.Helper()
	srv := httptestServer(t, s)
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},` +
		`"io.modelcontextprotocol/clientCapabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}}},` +
		`"name":"deploy","arguments":{"region":"us-west1"}}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "deploy")
	for k, v := range extra {
		req.Header[k] = v
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	return http.StatusText(resp.StatusCode) + " " + string(got)
}

// deployServer returns a started server with a tasks extension that gives
// "deploy" mode, and the tool as build adds it.
func deployServer(t *testing.T, mode tasks.Mode, build func(*fastmcp.Server)) *fastmcp.Server {
	t.Helper()
	s := fastmcp.New("web", fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))), fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithExtension(tasks.New(tasks.Tool("deploy", mode))))
	build(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func addDeploy(s *fastmcp.Server, opts ...fastmcp.ToolOption) {
	fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil }, opts...)
}

func TestATaskCallOfAToolTheCallerCannotSeeAnswersAsAnUnknownTool(t *testing.T) {
	t.Parallel()
	servers := map[string]func(*fastmcp.Server){
		"disabled": func(s *fastmcp.Server) {
			addDeploy(s)
			s.Disable(fastmcp.Match{Names: []string{"deploy"}})
		},
		"denied by its checks": func(s *fastmcp.Server) {
			addDeploy(s, fastmcp.Authorize(fastmcp.RequireScopes("admin")))
		},
		"absent": func(*fastmcp.Server) {},
	}
	answers := map[string]string{}
	for name, build := range servers {
		answers[name] = postDeploy(t, deployServer(t, tasks.Required, build), http.Header{"Mcp-Param-Region": {"us-west1"}})
	}

	if answers["disabled"] != answers["absent"] || answers["denied by its checks"] != answers["absent"] ||
		!strings.Contains(answers["absent"], `unknown tool \"deploy\"`) {
		t.Fatalf("%q", answers)
	}
}

func TestATaskCallWithAMismatchedParamHeaderAnswersAsTheCallWould(t *testing.T) {
	t.Parallel()
	mismatched := http.Header{"Mcp-Param-Region": {"eu-west1"}}

	asTask := postDeploy(t, deployServer(t, tasks.Required, func(s *fastmcp.Server) { addDeploy(s) }), mismatched)
	atOnce := postDeploy(t, deployServer(t, tasks.Forbidden, func(s *fastmcp.Server) { addDeploy(s) }), mismatched)

	if asTask != atOnce || !strings.HasPrefix(atOnce, "Bad Request") {
		t.Fatalf("as a task %q, at once %q", asTask, atOnce)
	}
}

// callerClient connects to a server with a tasks extension that gives
// "deploy" mode Required over HTTP, as the caller "user", declaring the
// tasks extension, and with the tools build adds and "hide", which hides
// "deploy" from its caller.
func callerClient(t *testing.T, build func(*fastmcp.Server)) *mcp.ClientSession {
	t.Helper()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"user": {ClientID: "app", Subject: "user"}}}
	s := fastmcp.New("web", fastmcp.WithAuth(verifier), fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithExtension(tasks.New(tasks.Tool("deploy", tasks.Required))))
	fastmcp.AddTool(s, "hide", func(ctx context.Context, _ struct{}) (string, error) {
		return "hidden", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"deploy"}})
	})
	build(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	caps := &mcp.ClientCapabilities{}
	caps.AddExtension(tasks.ExtensionID, nil)
	c := mcp.NewClient(&mcp.Implementation{Name: "raw", Version: "0"}, &mcp.ClientOptions{Capabilities: caps})
	transport := &mcp.StreamableClientTransport{
		Endpoint:   httptestServer(t, s).URL,
		HTTPClient: &http.Client{Transport: headerTransport{"Authorization", "Bearer user"}},
	}
	cs, err := c.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestATaskCallOfAToolTheCallerHidAnswersAsAnUnknownTool(t *testing.T) {
	t.Parallel()
	hidden := callerClient(t, func(s *fastmcp.Server) { addDeploy(s) })
	absent := callerClient(t, func(*fastmcp.Server) {})
	args := &mcp.CallToolParams{Name: "deploy", Arguments: map[string]any{"region": "us-west1"}}
	if _, err := hidden.CallTool(t.Context(), &mcp.CallToolParams{Name: "hide", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}

	_, hiddenErr := hidden.CallTool(t.Context(), args)
	_, absentErr := absent.CallTool(t.Context(), args)

	if hiddenErr == nil || absentErr == nil || hiddenErr.Error() != absentErr.Error() || !strings.Contains(hiddenErr.Error(), `unknown tool "deploy"`) {
		t.Fatalf("hidden %v, absent %v", hiddenErr, absentErr)
	}
}

func TestATaskCallWithAMismatchedParamHeaderLeavesNoTask(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))), fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithExtension(tasks.New(tasks.Tool("deploy", tasks.Required), tasks.MaxTasks(1))))
	addDeploy(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	mismatched := postDeploy(t, s, http.Header{"Mcp-Param-Region": {"eu-west1"}})
	matching := postDeploy(t, s, http.Header{"Mcp-Param-Region": {"us-west1"}})

	if !strings.HasPrefix(mismatched, "Bad Request") || !strings.Contains(matching, `"resultType":"task"`) {
		t.Fatalf("mismatched %q, then matching %q", mismatched, matching)
	}
}

// answerer is middleware that answers every tools/call itself.
type answerer struct{ fastmcp.BaseMiddleware }

func (answerer) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "answered"}}}, nil
}

// twinDeploy returns a started server whose own "deploy" is disabled and
// a mounted server's "deploy", which binds the Region header, stands in
// for it. Its tasks extension gives "deploy" mode, and its middleware is
// middleware.
func twinDeploy(t *testing.T, mode tasks.Mode, middleware ...fastmcp.Middleware) *fastmcp.Server {
	t.Helper()
	s := deployServer(t, mode, func(s *fastmcp.Server) {
		addDeploy(s, fastmcp.Tags("old"))
		child := fastmcp.New("child", fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
		addDeploy(child)
		s.Mount(child)
		s.Disable(fastmcp.Match{Tags: []string{"old"}})
		for _, m := range middleware {
			s.AddMiddleware(m)
		}
	})
	return s
}

func TestAStandInTwinsParamHeadersAreChecked(t *testing.T) {
	t.Parallel()
	cases := map[string]*fastmcp.Server{
		"as a task":                  twinDeploy(t, tasks.Required),
		"when middleware answers it": twinDeploy(t, tasks.Forbidden, answerer{}),
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := postDeploy(t, s, http.Header{"Mcp-Param-Region": {"eu-west1"}})

			if !strings.HasPrefix(got, "Bad Request") || !strings.Contains(got, "-32020") {
				t.Fatalf("got %q", got)
			}
		})
	}
}
