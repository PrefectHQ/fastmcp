package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func TestLoggingLogsTheStartAndTheSuccessOfARequest(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	c := connect(t, nil, middleware.NewLoggingMiddleware(middleware.LoggingOptions{
		Logger:  logger,
		Methods: []string{"tools/call"},
	}))

	if _, err := c.CallTool(t.Context(), "echo", map[string]any{"text": "hi"}); err != nil {
		t.Fatal(err)
	}

	got := logs.messages()
	if len(got) != 2 {
		t.Fatalf("logged %q, want two messages", got)
	}
	if got[0] != "event=request_start method=tools/call source=client" {
		t.Errorf("start = %q", got[0])
	}
	if !regexp.MustCompile(`^event=request_success method=tools/call source=client duration_ms=[0-9.]+$`).MatchString(got[1]) {
		t.Errorf("success = %q", got[1])
	}
}

func TestStructuredLoggingLogsEachMessageAsJSON(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	c := connect(t, nil, middleware.NewStructuredLoggingMiddleware(middleware.LoggingOptions{
		Logger:  logger,
		Methods: []string{"tools/call"},
	}))

	if _, err := c.CallTool(t.Context(), "echo", map[string]any{"text": "hi"}); err != nil {
		t.Fatal(err)
	}

	got := logs.messages()
	if got[0] != `{"event": "request_start", "method": "tools/call", "source": "client"}` {
		t.Errorf("start = %q", got[0])
	}
	var success map[string]any
	if err := json.Unmarshal([]byte(got[1]), &success); err != nil {
		t.Fatalf("success %q is not JSON: %v", got[1], err)
	}
	if success["event"] != "request_success" || success["method"] != "tools/call" {
		t.Errorf("success = %v", success)
	}
	if _, ok := success["duration_ms"].(float64); !ok {
		t.Errorf("success has no duration_ms number: %v", success)
	}
}

func TestLoggingNamesNotificationsAsSuch(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger})
	req := &mcp.ServerRequest[*mcp.InitializedParams]{Params: &mcp.InitializedParams{}}

	_, err := m.OnMessage(t.Context(), "notifications/initialized", req, succeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := logs.messages()[0]; got != "event=notification_start method=notifications/initialized source=client" {
		t.Errorf("start = %q", got)
	}
}

func TestLoggingLogsAnErrorAtErrorLevel(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger})

	_, err := m.OnMessage(t.Context(), "tools/call", request("x", ""), failWith(&jsonrpc.Error{Code: -32000, Message: "refused"}))

	if err == nil {
		t.Fatal("the error was swallowed")
	}
	records := logs.all()
	if records[1].level != slog.LevelError {
		t.Errorf("level = %v, want error", records[1].level)
	}
	if !strings.HasSuffix(records[1].msg, " error=refused") || !strings.HasPrefix(records[1].msg, "event=request_error ") {
		t.Errorf("error message = %q", records[1].msg)
	}
}

func TestLoggingLogsOtherMessagesAtTheConfiguredLevel(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, Level: slog.LevelDebug})

	_, _ = m.OnMessage(t.Context(), "tools/call", request("x", ""), succeed)

	for _, r := range logs.all() {
		if r.level != slog.LevelDebug {
			t.Errorf("%q logged at %v, want debug", r.msg, r.level)
		}
	}
}

func TestLoggingSkipsMethodsOutsideTheList(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		methods []string
		want    int
	}{
		{"nil logs everything", nil, 2},
		{"a listed method is logged", []string{"tools/call"}, 2},
		{"an unlisted method is skipped", []string{"prompts/get"}, 0},
		{"an empty list logs nothing", []string{}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger, logs := newLogCapture()
			m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, Methods: tt.methods})

			_, _ = m.OnMessage(t.Context(), "tools/call", request("x", ""), succeed)

			if got := len(logs.all()); got != tt.want {
				t.Errorf("logged %d messages, want %d", got, tt.want)
			}
		})
	}
}

func TestLoggingPayloadOptions(t *testing.T) {
	t.Parallel()
	const payload = `{"name":"echo","arguments":{"text":"hello"}}`
	tests := []struct {
		name string
		opts middleware.LoggingOptions
		want string
	}{
		{
			"payload",
			middleware.LoggingOptions{IncludePayloads: true},
			`event=request_start method=tools/call source=client payload=` + payload + ` payload_type=CallToolParamsRaw`,
		},
		{
			"length",
			middleware.LoggingOptions{IncludePayloadLength: true},
			`event=request_start method=tools/call source=client payload_length=44`,
		},
		{
			"tokens",
			middleware.LoggingOptions{EstimatePayloadTokens: true},
			`event=request_start method=tools/call source=client payload_tokens=11`,
		},
		{
			"truncated payload, whole length",
			middleware.LoggingOptions{IncludePayloads: true, IncludePayloadLength: true, MaxPayloadLength: 10},
			`event=request_start method=tools/call source=client payload_length=44 payload={"name":"e... payload_type=CallToolParamsRaw`,
		},
		{
			"custom serializer",
			middleware.LoggingOptions{IncludePayloads: true, PayloadSerializer: func(any) (string, error) { return "custom", nil }},
			`event=request_start method=tools/call source=client payload=custom payload_type=CallToolParamsRaw`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger, logs := newLogCapture()
			tt.opts.Logger = logger
			m := middleware.NewLoggingMiddleware(tt.opts)

			_, _ = m.OnMessage(t.Context(), "tools/call", request("echo", `{"text":"hello"}`), succeed)

			if got := logs.messages()[0]; got != tt.want {
				t.Errorf("start = %q\nwant    %q", got, tt.want)
			}
		})
	}
}

func TestStructuredLoggingHasNoPayloadLimitByDefault(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewStructuredLoggingMiddleware(middleware.LoggingOptions{Logger: logger, IncludePayloads: true})
	long := strings.Repeat("a", 1500)

	_, _ = m.OnMessage(t.Context(), "tools/call", request("echo", `{"text":"`+long+`"}`), succeed)

	if got := logs.messages()[0]; !strings.Contains(got, long) || strings.Contains(got, "...") {
		t.Errorf("the payload was cut: %.200q", got)
	}
}

func TestLoggingCutsPayloadsAtAThousandCharactersByDefault(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, IncludePayloads: true})

	_, _ = m.OnMessage(t.Context(), "tools/call", request("echo", `{"text":"`+strings.Repeat("a", 1500)+`"}`), succeed)

	if got := logs.messages()[0]; !strings.Contains(got, strings.Repeat("a", 900)+"... ") || strings.Contains(got, strings.Repeat("a", 1000)) {
		t.Errorf("the payload was not cut at 1000: %.200q", got)
	}
}

func TestLoggingNoLimitWhenMaxPayloadLengthIsNegative(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, IncludePayloads: true, MaxPayloadLength: -1})
	long := strings.Repeat("a", 1500)

	_, _ = m.OnMessage(t.Context(), "tools/call", request("echo", `{"text":"`+long+`"}`), succeed)

	if got := logs.messages()[0]; !strings.Contains(got, long) {
		t.Errorf("the payload was cut: %.200q", got)
	}
}

func TestLoggingFallsBackToJSONWhenTheSerializerFails(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{
		Logger:          logger,
		IncludePayloads: true,
		PayloadSerializer: func(any) (string, error) {
			return "", errors.New("cannot")
		},
	})

	_, _ = m.OnMessage(t.Context(), "tools/call", request("echo", `{"a":1}`), succeed)

	got := logs.all()
	if got[0].level != slog.LevelWarn || !strings.Contains(got[0].msg, "cannot") {
		t.Errorf("first record = %v %q, want a warning that names the error", got[0].level, got[0].msg)
	}
	if !strings.Contains(got[1].msg, `payload={"name":"echo","arguments":{"a":1}}`) {
		t.Errorf("start = %q, want the JSON payload", got[1].msg)
	}
}

func TestLoggingFallsBackToTheValueWhenParamsDoNotEncode(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, IncludePayloads: true})
	req := &mcp.ServerRequest[*mcp.CallToolParams]{Params: &mcp.CallToolParams{Name: "x", Arguments: make(chan int)}}

	_, _ = m.OnMessage(t.Context(), "tools/call", req, succeed)

	if got := logs.messages()[0]; !strings.Contains(got, "payload_type=CallToolParams") {
		t.Errorf("start = %q, want a payload", got)
	}
}

func TestLoggingNamesMissingParamsNil(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, IncludePayloads: true})
	var req mcp.Request = &mcp.ServerRequest[*mcp.InitializedParams]{}

	_, _ = m.OnMessage(t.Context(), "notifications/initialized", req, succeed)

	if got := logs.messages()[0]; !strings.Contains(got, "payload_type=InitializedParams") {
		t.Errorf("start = %q", got)
	}
}

func TestLoggingDoesNotLogHiddenErrorDetailsUnlessAsked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		details bool
		want    string
		notWant string
	}{
		{"hidden by default", false, "error=(*errors.errorString; details hidden)", "hunter2"},
		{"shown on request", true, "hunter2", "details hidden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger, logs := newLogCapture()
			c := connect(t, []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
				middleware.NewLoggingMiddleware(middleware.LoggingOptions{
					Logger:       logger,
					Methods:      []string{"tools/call"},
					ErrorDetails: tt.details,
				}))

			_, err := c.CallTool(t.Context(), "leaky", nil)

			if err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("the client saw %v, want a masked error", err)
			}
			if got := logs.text(); !strings.Contains(got, tt.want) || strings.Contains(got, tt.notWant) {
				t.Errorf("log = %q, want %q and not %q", got, tt.want, tt.notWant)
			}
		})
	}
}

func TestLoggingShowsAMessageForTheCallerEvenWhenMasked(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	c := connect(t, []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
		middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger, Methods: []string{"tools/call"}}))

	_, _ = c.CallTool(t.Context(), "polite", nil)

	if got := logs.text(); !strings.Contains(got, "error=the quantity must be positive") {
		t.Errorf("log = %q, want the message written for the caller", got)
	}
}

func TestLoggingShowsARateLimitMessage(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	limited := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 1, Burst: 1, Global: true})
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{Logger: logger})
	admitted(t, limited, 1)

	_, _ = m.OnMessage(t.Context(), "tools/call", request("x", ""), func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return limited.OnRequest(ctx, method, req, succeed)
	})

	if got := logs.text(); !strings.Contains(got, "error=Global rate limit exceeded") {
		t.Errorf("log = %q", got)
	}
}
