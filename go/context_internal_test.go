package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// handBuiltContext returns the context of a request built by hand, with no
// session behind it.
func handBuiltContext(t *testing.T, req *mcp.CallToolRequest) context.Context {
	t.Helper()
	ctx, _, err := begin(t.Context(), New("s"), req, binding{Method: "tools/call", Name: "t"}, req.Params.InputResponses, "")
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// logRecorder returns client options that send the data of each log
// notification to the returned channel.
//
//nolint:staticcheck // SA1019: 2026-07-28 deprecates logging, but Logger still sends it.
func logRecorder() (*mcp.ClientOptions, <-chan *mcp.LoggingMessageParams) {
	logs := make(chan *mcp.LoggingMessageParams, 10)
	return &mcp.ClientOptions{
		LoggingMessageHandler: func(_ context.Context, req *mcp.LoggingMessageRequest) { logs <- req.Params },
	}, logs
}

// callAtLevel calls a tool with the log level the client asks for in _meta.
//
//nolint:staticcheck // SA1019: 2026-07-28 deprecates logging, but Logger still sends it.
func callAtLevel(t *testing.T, cs *mcp.ClientSession, name string, level mcp.LoggingLevel) {
	t.Helper()
	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: name,
		Meta: mcp.Meta{mcp.MetaKeyLogLevel: level},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLoggerSendsRecordsAtTheRequestedLevel(t *testing.T) {
	t.Parallel()
	s := New("s")
	addRoundTool(s, "log", func(ctx context.Context, _ *request) (string, error) {
		logger := Logger(ctx)
		logger.Debug("below the level")
		logger.With("note", "7").WithGroup("g").Warn("deleting", "why", "asked", "level", "high")
		return "", nil
	})
	opts, logs := logRecorder()
	cs := connectInternal(t, s, opts)

	callAtLevel(t, cs, "log", "info")

	got := <-logs
	want := map[string]any{"msg": "deleting", "extra": map[string]any{
		"note": "7", "g": map[string]any{"why": "asked", "level": "high"},
	}}
	if got.Level != "warning" || !reflect.DeepEqual(got.Data, want) {
		t.Fatalf("got %s %v", got.Level, got.Data)
	}
}

func TestLoggerKeepsExtraSeparateFromTheMessage(t *testing.T) {
	t.Parallel()
	s := New("s")
	addRoundTool(s, "log", func(ctx context.Context, _ *request) (string, error) {
		token := VerifiedToken{Token: "secret", ClientID: "worker"}
		Logger(ctx).Info("answer", "msg", "attribute", "extra", 42, slog.Group("sender", "user", token))
		return "", nil
	})
	opts, logs := logRecorder()
	cs := connectInternal(t, s, opts)

	callAtLevel(t, cs, "log", "info")

	got := <-logs
	data, _ := got.Data.(map[string]any)
	extra, _ := data["extra"].(map[string]any)
	sender, _ := extra["sender"].(map[string]any)
	user, _ := sender["user"].(map[string]any)
	if len(data) != 2 || data["msg"] != "answer" || extra["msg"] != "attribute" ||
		extra["extra"] != 42.0 || user["clientID"] != "worker" || user["Token"] != nil {
		t.Fatalf("got %v", got.Data)
	}
}

type loggingValue struct{ logger *slog.Logger }

func (v loggingValue) LogValue() slog.Value {
	v.logger.Info("inner")
	return slog.StringValue("resolved")
}

func TestLoggerCanLogWhileResolvingAValue(t *testing.T) {
	t.Parallel()
	s := New("s")
	addRoundTool(s, "log", func(ctx context.Context, _ *request) (string, error) {
		logger := Logger(ctx).With("id", "7").WithGroup("group")
		done := make(chan struct{})
		go func() {
			defer close(done)
			logger.Info("outer", "value", loggingValue{logger})
		}()
		select {
		case <-done:
			return "", nil
		case <-time.After(5 * time.Second):
			return "", errors.New("logger blocked while resolving its value")
		}
	})
	opts, logs := logRecorder()
	cs := connectInternal(t, s, opts)

	callAtLevel(t, cs, "log", "debug")

	for _, want := range []map[string]any{
		{"msg": "inner", "extra": map[string]any{"id": "7"}},
		{"msg": "outer", "extra": map[string]any{"id": "7", "group": map[string]any{"value": "resolved"}}},
	} {
		select {
		case got := <-logs:
			if !reflect.DeepEqual(got.Data, want) {
				t.Fatalf("got %v, want %v", got.Data, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing log %v", want)
		}
	}
}

func TestLoggerSendsNothingWithoutARequestedLevel(t *testing.T) {
	t.Parallel()
	s := New("s")
	addRoundTool(s, "log", func(ctx context.Context, _ *request) (string, error) {
		Logger(ctx).Error("unasked")
		return "", nil
	})
	addRoundTool(s, "log at info", func(ctx context.Context, _ *request) (string, error) {
		Logger(ctx).Info("asked")
		return "", nil
	})
	opts, logs := logRecorder()
	cs := connectInternal(t, s, opts)

	// Notifications on one session arrive in order, so the first one
	// received shows whether the first call sent anything.
	callText(t, cs, "log", nil)
	callAtLevel(t, cs, "log at info", "info")

	got := <-logs
	if !reflect.DeepEqual(got.Data, map[string]any{"msg": "asked", "extra": nil}) {
		t.Fatalf("got %v", got.Data)
	}
}

func TestLoggerWithoutASessionDiscards(t *testing.T) {
	t.Parallel()
	ctx := handBuiltContext(t, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

	if Logger(ctx) != discardLogger {
		t.Fatal("got a logger that sends")
	}
}

// progressRecorder returns client options that send each progress
// notification to the returned channel.
func progressRecorder() (*mcp.ClientOptions, <-chan *mcp.ProgressNotificationParams) {
	notes := make(chan *mcp.ProgressNotificationParams, 10)
	return &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			notes <- req.Params
		},
	}, notes
}

func TestProgressSendsOnlyWhenTheClientAsked(t *testing.T) {
	t.Parallel()
	s := New("s")
	addRoundTool(s, "work", func(ctx context.Context, _ *request) (string, error) {
		Progress(ctx, 1, 2, "querying")
		return RequestID(ctx), nil
	})
	opts, notes := progressRecorder()
	cs := connectInternal(t, s, opts)
	asked := &mcp.CallToolParams{Name: "work"}
	asked.SetProgressToken("tok")

	// Notifications on one session arrive in order, so the first one
	// received shows whether the unasked call sent anything.
	callText(t, cs, "work", nil)
	res, err := cs.CallTool(t.Context(), asked)
	if err != nil {
		t.Fatal(err)
	}

	got := <-notes
	if got.ProgressToken != "tok" || got.Progress != 1 || got.Total != 2 || got.Message != "querying" {
		t.Fatalf("got %+v", got)
	}
	if id, _ := res.Content[0].(*mcp.TextContent); id.Text == "" {
		t.Fatal("the request had no id")
	}
}

func TestProgressWithoutASessionDoesNothing(t *testing.T) {
	t.Parallel()
	params := &mcp.CallToolParamsRaw{}
	params.SetProgressToken("tok")
	ctx := handBuiltContext(t, &mcp.CallToolRequest{Params: params})

	Progress(ctx, 1, 0, "")
}

func TestRequestIDAndHeadersInARequest(t *testing.T) {
	t.Parallel()
	id, err := jsonrpc.MakeID("req-1")
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{"X-Trace": {"abc"}}
	ctx := handBuiltContext(t, &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{},
		ID:     id,
		Extra:  &mcp.RequestExtra{Header: header},
	})

	if got := RequestID(ctx); got != "req-1" {
		t.Fatalf("got id %q", got)
	}
	if got := Headers(ctx).Get("X-Trace"); got != "abc" {
		t.Fatalf("got header %q", got)
	}
}

func TestStateInOneRound(t *testing.T) {
	t.Parallel()
	ctx := handBuiltContext(t, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

	if err := SetState(ctx, "count", 3); err != nil {
		t.Fatal(err)
	}
	count, countOK := State[int](ctx, "count")
	_, missingOK := State[int](ctx, "missing")
	_, wrongTypeOK := State[string](ctx, "count")

	if count != 3 || !countOK || missingOK || wrongTypeOK {
		t.Fatalf("got %d %v, missing %v, wrong type %v", count, countOK, missingOK, wrongTypeOK)
	}
}

func TestSetStateRefusesAValueThatDoesNotMarshal(t *testing.T) {
	t.Parallel()
	ctx := handBuiltContext(t, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

	err := SetState(ctx, "ch", make(chan int))

	if err == nil || err.Error() != `fastmcp: state "ch" does not marshal to JSON: json: unsupported type: chan int` {
		t.Fatalf("got %v", err)
	}
	if _, ok := State[any](ctx, "ch"); ok {
		t.Fatal("the value was stored")
	}
}

// countRounds asks for input until the third round, storing the round
// number each time, and reports what it read back from the round before.
func countRounds(ctx context.Context, _ *request) (string, error) {
	round, _ := State[int](ctx, "round")
	if err := SetState(ctx, "round", round+1); err != nil {
		return "", err
	}
	if round < 2 {
		return "", NeedInput(ask(fmt.Sprint("question ", round)))
	}
	return fmt.Sprint("read round ", round), nil
}

func TestSetStateIsReadBackOnTheRetry(t *testing.T) {
	t.Parallel()
	s := New("s")
	addRoundTool(s, "count", countRounds)
	cs := connectInternal(t, s, &mcp.ClientOptions{ElicitationHandler: echoAnswers})

	got := callText(t, cs, "count", nil)

	if got != "read round 2" {
		t.Fatalf("got %q", got)
	}
}

func TestHeadersWithholdCredentialsAndConnectionHeaders(t *testing.T) {
	t.Parallel()
	header := http.Header{
		"Authorization":       {"Bearer secret"},
		"Cookie":              {"session=1"},
		"Proxy-Authorization": {"Basic x"},
		"Proxy-Authenticate":  {"Basic"},
		"Proxy-Connection":    {"keep-alive"},
		"Host":                {"example.com"},
		"Content-Length":      {"2"},
		"Content-Type":        {"application/json"},
		"Accept":              {"*/*"},
		"Connection":          {"close"},
		"Transfer-Encoding":   {"chunked"},
		"Upgrade":             {"websocket"},
		"Te":                  {"trailers"},
		"Keep-Alive":          {"timeout=5"},
		"Expect":              {"100-continue"},
		"Mcp-Session-Id":      {"s"},
		"X-Tenant":            {"acme"},
		"Mcp-Method":          {"tools/call"},
	}
	ctx := handBuiltContext(t, &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{},
		Extra:  &mcp.RequestExtra{Header: header},
	})

	got := Headers(ctx)
	all := AllHeaders(ctx)

	if len(got) != 2 || got.Get("X-Tenant") != "acme" || got.Get("Mcp-Method") != "tools/call" {
		t.Fatalf("Headers returned %v", got)
	}
	if len(all) != len(header) || all.Get("Authorization") != "Bearer secret" {
		t.Fatalf("AllHeaders returned %v", all)
	}
}

func TestHeadersReturnCopies(t *testing.T) {
	t.Parallel()
	ctx := handBuiltContext(t, &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{},
		Extra:  &mcp.RequestExtra{Header: http.Header{"X-Tenant": {"acme"}, "Authorization": {"Bearer secret"}}},
	})

	Headers(ctx).Set("X-Tenant", "changed")
	AllHeaders(ctx).Set("Authorization", "changed")

	if got := Headers(ctx).Get("X-Tenant"); got != "acme" {
		t.Fatalf("Headers: got %q", got)
	}
	if got := AllHeaders(ctx).Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("AllHeaders: got %q", got)
	}
}

func TestRequestFunctionsOnARequestBuiltByHand(t *testing.T) {
	t.Parallel()
	ctx := withRequest(t.Context(), &request{src: newLiveSource("tools/list", &mcp.ListToolsRequest{})})

	_, sessionFound := Session(ctx)

	if RequestMeta(ctx) != nil || sessionFound {
		t.Fatalf("got meta %v, session %v", RequestMeta(ctx), sessionFound)
	}
}
