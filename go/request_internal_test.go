package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// addRoundTool registers a raw SDK tool that wraps handler with begin and
// finish, the way the tool wrapper does.
func addRoundTool(s *Server, name string, handler func(context.Context, *request) (string, error)) {
	s.mcp.AddTool(&mcp.Tool{Name: name, InputSchema: &jsonschema.Schema{Type: "object"}},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			b := binding{Method: "tools/call", Name: req.Params.Name, Args: req.Params.Arguments}
			ctx, r, err := begin(ctx, s, req, b, req.Params.InputResponses, req.Params.RequestState)
			if err != nil {
				return nil, err
			}
			text, err := handler(ctx, r)
			requests, state, err := r.finish(err)
			if err != nil {
				return nil, err
			}
			// The SDK refuses a result with both content and input
			// requests.
			if requests != nil {
				return &mcp.CallToolResult{InputRequests: requests, RequestState: state}, nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
}

// echoAnswers answers each elicitation with its own message, so a test can
// tell which question an answer belongs to.
func echoAnswers(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"v": req.Params.Message}}, nil
}

func connectInternal(t *testing.T, s *Server, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, opts)
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: protocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func ask(id string) mcp.InputRequestMap {
	return mcp.InputRequestMap{id: &mcp.ElicitParams{
		Message: id,
		RequestedSchema: &jsonschema.Schema{
			Type:       "object",
			Properties: map[string]*jsonschema.Schema{"v": {Type: "string"}},
		},
	}}
}

// twoQuestions asks "a", then "b", and stores a state value in the first
// round, so the last round sees an earlier answer, this round's answer, and
// the stored value.
func twoQuestions(_ context.Context, r *request) (string, error) {
	a, ok := r.answer("a")
	if !ok {
		r.putState("seen", json.RawMessage(`"first round"`))
		return "", NeedInput(ask("a"))
	}
	b, ok := r.answer("b")
	if !ok {
		return "", NeedInput(ask("b"))
	}
	seen, _ := r.getState("seen")
	return fmt.Sprintf("%v %v %s", a.Content["v"], b.Content["v"], seen), nil
}

func callText(t *testing.T, cs *mcp.ClientSession, name string, args any) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	return text.Text
}

func TestRoundsCarryAnswersAndState(t *testing.T) {
	t.Parallel()
	s := New("rounds")
	addRoundTool(s, "two", twoQuestions)
	cs := connectInternal(t, s, &mcp.ClientOptions{ElicitationHandler: echoAnswers})

	got := callText(t, cs, "two", map[string]any{"id": "7"})

	if got != `a b "first round"` {
		t.Fatalf("got %q", got)
	}
}

func TestRetryWithForgedStateIsInvalidParams(t *testing.T) {
	t.Parallel()
	s := New("rounds")
	addRoundTool(s, "two", twoQuestions)
	cs := connectInternal(t, s, nil)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "two", RequestState: "forged"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "Invalid or expired requestState" {
		t.Fatalf("got %v", err)
	}
}

func TestFreezeFlag(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		use  func(*Server)
		want bool
	}{
		"new":       {func(*Server) {}, false},
		"in memory": {func(s *Server) { s.InMemory() }, true},
		"mcp":       {func(s *Server) { s.MCP() }, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := New("s")

			tc.use(s)

			if got := s.serving.Load(); got != tc.want {
				t.Fatalf("serving is %v", got)
			}
		})
	}
}

// newRequest returns a request value for a tool call built by hand, with no
// session behind it.
func newRequest(t *testing.T, s *Server, req *mcp.CallToolRequest) *request {
	t.Helper()
	_, r, err := begin(t.Context(), s, req, binding{Method: "tools/call", Name: "t"}, req.Params.InputResponses, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRequestFromFindsTheValueBeginInstalled(t *testing.T) {
	t.Parallel()
	s := New("s")
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}

	ctx, want, err := begin(t.Context(), s, req, binding{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	if got, ok := requestFrom(ctx); !ok || got != want {
		t.Fatalf("got %v, %v", got, ok)
	}
}

func TestRequestFromIsEmptyOutsideARequest(t *testing.T) {
	t.Parallel()
	if _, ok := requestFrom(context.Background()); ok {
		t.Fatal("found a request in a background context")
	}
}

func TestRequestID(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		id   any
		want string
	}{
		"number": {float64(7), "7"},
		"string": {"abc", "abc"},
		"none":   {nil, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id, err := jsonrpc.MakeID(tc.id)
			if err != nil {
				t.Fatal(err)
			}
			r := newRequest(t, New("s"), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}, ID: id})

			if got := r.src.id(); got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestRequestHeader(t *testing.T) {
	t.Parallel()
	header := http.Header{"X-Trace": {"1"}}
	cases := map[string]struct {
		extra *mcp.RequestExtra
		want  http.Header
	}{
		"http":      {&mcp.RequestExtra{Header: header}, header},
		"in memory": {nil, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequest(t, New("s"), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}, Extra: tc.extra})

			if got := r.src.header(); got.Get("X-Trace") != tc.want.Get("X-Trace") || (got == nil) != (tc.want == nil) {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestProgressWithoutParamsDoesNothing(t *testing.T) {
	t.Parallel()
	ctx := withRequest(t.Context(), &request{src: newLiveSource("tools/list", &mcp.ListToolsRequest{})})

	Progress(ctx, 1, 2, "half")
}

func TestRequestSessionIsTheServerSession(t *testing.T) {
	t.Parallel()
	s := New("s")
	sessions := make(chan *mcp.ServerSession, 1)
	addRoundTool(s, "session", func(_ context.Context, r *request) (string, error) {
		src, _ := r.src.(liveSource)
		sessions <- src.session()
		return "", nil
	})
	cs := connectInternal(t, s, nil)

	callText(t, cs, "session", nil)

	if got := <-sessions; got == nil {
		t.Fatal("no session")
	}
}

func TestRequestSessionIsNilWithoutOne(t *testing.T) {
	t.Parallel()
	src := newLiveSource("tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

	if got := src.session(); got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestAnswer(t *testing.T) {
	t.Parallel()
	accepted := &mcp.ElicitResult{Action: "accept"}
	declined := &mcp.ElicitResult{Action: "decline"}
	r := &request{
		//nolint:staticcheck // SA1019: a roots answer is the simplest response that is not an elicitation
		responses: mcp.InputResponseMap{"now": accepted, "roots": &mcp.ListRootsResult{}, "both": accepted},
		earlier:   mcp.InputResponseMap{"before": declined, "both": declined},
	}
	cases := map[string]struct {
		id     string
		want   *mcp.ElicitResult
		wantOK bool
	}{
		"this round":         {"now", accepted, true},
		"earlier round":      {"before", declined, true},
		"this round wins":    {"both", accepted, true},
		"not an elicitation": {"roots", nil, false},
		"never asked":        {"missing", nil, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, ok := r.answer(tc.id)

			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("got %v, %v", got, ok)
			}
		})
	}
}

func TestStateValues(t *testing.T) {
	t.Parallel()
	r := &request{}

	r.putState("k", json.RawMessage(`1`))
	got, ok := r.getState("k")
	_, missing := r.getState("other")

	if string(got) != "1" || !ok || missing {
		t.Fatalf("got %s, %v, %v", got, ok, missing)
	}
}

var errSecret = errors.New("password=hunter2")

func TestFinish(t *testing.T) {
	t.Parallel()
	rpcErr := &jsonrpc.Error{Code: 1, Message: "custom"}
	shown := Errorf("query must not be empty")
	masked := []ServerOption{WithMaskErrorDetails(), WithLogger(slog.New(slog.DiscardHandler))}
	wrappedRPC := fmt.Errorf("wrapped: %w", rpcErr)
	wrappedShown := fmt.Errorf("db: %w", shown)
	// finish does not mask: the dispatcher masks after the middleware.
	cases := map[string]struct {
		opts []ServerOption
		err  error
		want error
	}{
		"nil":                           {nil, nil, nil},
		"json-rpc error":                {masked, rpcErr, rpcErr},
		"wrapped json-rpc error":        {nil, wrappedRPC, wrappedRPC},
		"wrapped json-rpc error masked": {masked, wrappedRPC, wrappedRPC},
		"plain error":                   {nil, errSecret, errSecret},
		"plain error masked":            {masked, errSecret, errSecret},
		"fastmcp error masked":          {masked, shown, shown},
		"wrapped fastmcp error masked":  {masked, wrappedShown, wrappedShown},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequest(t, New("s", tc.opts...), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

			requests, state, err := r.finish(tc.err)

			if requests != nil || state != "" || fmt.Sprint(err) != fmt.Sprint(tc.want) {
				t.Fatalf("got %v, %q, %v", requests, state, err)
			}
		})
	}
}

func TestInputRequestToAClientThatDeclaredNothing(t *testing.T) {
	t.Parallel()
	r := newRequest(t, New("s"), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

	_, _, err := r.finish(NeedInput(ask("a")))

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities {
		t.Fatalf("got %v", err)
	}
}

func TestNeedInputRefusesANilRequest(t *testing.T) {
	t.Parallel()
	cases := map[string]mcp.InputRequest{
		"nil interface": nil,
		"typed nil":     (*mcp.ElicitParams)(nil),
	}
	for name, nilRequest := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequest(t, New("s"), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

			_, _, err := r.finish(NeedInput(mcp.InputRequestMap{"a": nilRequest}))

			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Code != jsonrpc.CodeInternalError || !strings.Contains(rpcErr.Message, `input request "a" is nil`) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestNeedInputMessage(t *testing.T) {
	t.Parallel()
	if got := NeedInput(ask("a")).Error(); got != "fastmcp: the handler needs 1 inputs from the client" {
		t.Fatalf("got %q", got)
	}
}

func TestElicitationModeNeedsItsCapability(t *testing.T) {
	t.Parallel()
	form := &mcp.ElicitParams{Mode: "form", Message: "m"}
	unmarked := &mcp.ElicitParams{Message: "m"}
	url := &mcp.ElicitParams{Mode: "url", Message: "m", URL: "https://example.com", ElicitationID: "e"}
	inferredURL := &mcp.ElicitParams{Message: "m", URL: "https://example.com", ElicitationID: "e"}
	formOnly := &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}
	urlOnly := &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}
	both := &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{}}
	cases := map[string]struct {
		declared *mcp.ElicitationCapabilities
		ask      mcp.InputRequest
		wantData string // empty means the request may go out
	}{
		"form to an empty elicitation object": {&mcp.ElicitationCapabilities{}, form, ""},
		"unmarked to an empty object":         {&mcp.ElicitationCapabilities{}, unmarked, ""},
		"url to an empty elicitation object":  {&mcp.ElicitationCapabilities{}, url, `{"requiredCapabilities":{"elicitation":{"url":{}}}}`},
		"form to form":                        {formOnly, form, ""},
		"unmarked to form":                    {formOnly, unmarked, ""},
		"url to form only":                    {formOnly, url, `{"requiredCapabilities":{"elicitation":{"url":{}}}}`},
		"form to url only":                    {urlOnly, form, `{"requiredCapabilities":{"elicitation":{"form":{}}}}`},
		"unmarked to url only":                {urlOnly, unmarked, `{"requiredCapabilities":{"elicitation":{"form":{}}}}`},
		"url to url":                          {urlOnly, url, ""},
		"url inferred from its fields":        {urlOnly, inferredURL, ""},
		"inferred url to form only":           {formOnly, inferredURL, `{"requiredCapabilities":{"elicitation":{"url":{}}}}`},
		"form to both":                        {both, form, ""},
		"url to both":                         {both, url, ""},
		"form to no elicitation":              {nil, form, `{"requiredCapabilities":{"elicitation":{}}}`},
		"url to no elicitation":               {nil, url, `{"requiredCapabilities":{"elicitation":{"url":{}}}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequest(t, New("s"), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})
			r.src = detachedSource{snap: RequestSnapshot{ClientCapabilities: &mcp.ClientCapabilities{Elicitation: tc.declared}}}

			err := r.checkCapabilities(mcp.InputRequestMap{"a": tc.ask})

			if tc.wantData == "" {
				if err != nil {
					t.Fatalf("got %v", err)
				}
				return
			}
			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities || string(rpcErr.Data) != tc.wantData {
				t.Fatalf("got %v, data %s", err, rpcErr.Data)
			}
		})
	}
}
