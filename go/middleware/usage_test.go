package middleware_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// usageLog is a recorder that keeps every Usage it receives.
type usageLog struct {
	mu   sync.Mutex
	list []middleware.Usage
}

func (l *usageLog) RecordUsage(_ context.Context, u middleware.Usage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, u)
}

// only returns the one Usage recorded, and fails the test otherwise.
func (l *usageLog) only(t *testing.T) middleware.Usage {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.list) != 1 {
		t.Fatalf("recorded %d usages, want 1: %+v", len(l.list), l.list)
	}
	return l.list[0]
}

// salted returns usage options that record to log and hash with a salt.
func salted(log *usageLog) middleware.UsageOptions {
	return middleware.UsageOptions{Recorder: log, UserIDSalt: []byte("secret-salt")}
}

func TestUsageRecordsAToolCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := &usageLog{}
		m := middleware.NewUsageMiddleware(salted(log))

		_, err := m.OnCallTool(t.Context(), request("echo", ""), func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
			time.Sleep(50 * time.Millisecond)
			return &mcp.CallToolResult{}, nil
		})

		want := middleware.Usage{Method: "tools/call", Name: "echo", Duration: 50 * time.Millisecond}
		if got := log.only(t); err != nil || got != want {
			t.Errorf("got %+v, %v, want %+v", got, err, want)
		}
	})
}

func TestUsageRecordsAnErrorResultAsAToolError(t *testing.T) {
	t.Parallel()
	log := &usageLog{}
	m := middleware.NewUsageMiddleware(salted(log))

	_, _ = callThrough(t, m, "echo", &mcp.CallToolResult{IsError: true})

	if got := log.only(t); got.ErrorType != "tool_error" || got.StatusCode != "" {
		t.Errorf("got %+v", got)
	}
}

func TestUsageRecordsAPromptGet(t *testing.T) {
	t.Parallel()
	log := &usageLog{}
	c := connect(t, nil, middleware.NewUsageMiddleware(salted(log)))

	_, err := c.GetPrompt(t.Context(), "greet", nil)

	if got := log.only(t); err != nil || got.Method != "prompts/get" || got.Name != "greet" || got.ErrorType != "" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestUsageClassifiesFailuresByWhatTheClientReceives(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name       string
		ctx        context.Context
		err        error
		method     string
		errorType  string
		statusCode string
	}{
		{"a tool's failure", t.Context(), errors.New("boom"), "tools/call", "tool_error", ""},
		{"a server error code", t.Context(), &jsonrpc.Error{Code: -32000, Message: "x"}, "tools/call", "-32000", "-32000"},
		{"a code for the client's mistake", t.Context(), &jsonrpc.Error{Code: -32602, Message: "x"}, "tools/call", "", "-32602"},
		{"resource not found code", t.Context(), &jsonrpc.Error{Code: -32002, Message: "x"}, "prompts/get", "", "-32002"},
		{"a wrapped protocol error", t.Context(), fastmcp.Errorf("denied: %w", &jsonrpc.Error{Code: -32000}), "tools/call", "-32000", "-32000"},
		{"a prompt's failure", t.Context(), errors.New("boom"), "prompts/get", "-32603", "-32603"},
		{"a canceled request", canceled, context.Canceled, "tools/call", "cancelled", ""},
		{"a request past its deadline", canceled, context.DeadlineExceeded, "prompts/get", "cancelled", ""},
		{"a deadline error of the tool's own", t.Context(), context.DeadlineExceeded, "prompts/get", "-32603", "-32603"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			log := &usageLog{}
			m := middleware.NewUsageMiddleware(salted(log))

			var err error
			if tt.method == "tools/call" {
				_, err = m.OnCallTool(tt.ctx, request("x", ""), func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) { return nil, tt.err })
			} else {
				_, err = m.OnGetPrompt(tt.ctx, &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "x"}}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) { return nil, tt.err })
			}

			got := log.only(t)
			if !errors.Is(err, tt.err) || got.ErrorType != tt.errorType || got.StatusCode != tt.statusCode {
				t.Errorf("got %+v, %v; want error type %q, status %q", got, err, tt.errorType, tt.statusCode)
			}
		})
	}
}

func TestUsageNamesTheComponentOnlyWhenTheServerHasIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		call func(*client.Client) error
		want middleware.Usage
	}{
		{
			"a tool that fails",
			func(c *client.Client) error { _, err := c.CallTool(context.Background(), "leaky", nil); return err },
			middleware.Usage{Method: "tools/call", Name: "leaky", ErrorType: "tool_error"},
		},
		{
			"a tool the server does not have",
			func(c *client.Client) error { _, err := c.CallTool(context.Background(), "nothing", nil); return err },
			middleware.Usage{Method: "tools/call", StatusCode: "-32602"},
		},
		{
			"a prompt the server does not have",
			func(c *client.Client) error { _, err := c.GetPrompt(context.Background(), "nothing", nil); return err },
			middleware.Usage{Method: "prompts/get", StatusCode: "-32602"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			log := &usageLog{}
			c := connect(t, nil, middleware.NewUsageMiddleware(salted(log)))

			err := tt.call(c)

			got := log.only(t)
			got.Duration = 0
			if err == nil || got != tt.want {
				t.Errorf("got %+v, %v; want %+v and an error", got, err, tt.want)
			}
		})
	}
}

// connectWithToken connects to s over HTTP with a bearer token, behind a
// verifier that knows two tokens.
func connectWithToken(t *testing.T, token string, opts middleware.UsageOptions) *usageLog {
	t.Helper()
	log := &usageLog{}
	opts.Recorder = log
	s := newServer([]fastmcp.ServerOption{fastmcp.WithAuth(&auth.StaticTokenVerifier{
		Tokens: map[string]auth.StaticToken{
			"with-subject": {ClientID: "client-1", Subject: "user-1"},
			"client-only":  {ClientID: "client-2"},
			"nameless":     {},
		},
	})}, middleware.NewUsageMiddleware(opts))
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(web.Client()), client.WithBearerToken(token)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.CallTool(t.Context(), "echo", nil); err != nil {
		t.Fatal(err)
	}
	return log
}

func TestUsageReportsTheUser(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		token      string
		mode       middleware.UserIDMode
		user       string
		userHashed bool
	}{
		{"hashed by default", "with-subject", "", "d94f657ec9b6a8cda7595cc7d5b4f49a", true},
		{"hashed explicitly", "with-subject", middleware.UserIDHashed, "d94f657ec9b6a8cda7595cc7d5b4f49a", true},
		{"raw subject", "with-subject", middleware.UserIDRaw, "user-1", false},
		{"raw client when there is no subject", "client-only", middleware.UserIDRaw, "client-2", false},
		{"omitted", "with-subject", middleware.UserIDOmit, "", false},
		{"no identity", "nameless", middleware.UserIDRaw, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			log := connectWithToken(t, tt.token, middleware.UsageOptions{UserID: tt.mode, UserIDSalt: []byte("secret-salt")})

			got := log.only(t)

			if got.User != tt.user || got.UserHashed != tt.userHashed {
				t.Errorf("user = %q hashed = %v, want %q and %v", got.User, got.UserHashed, tt.user, tt.userHashed)
			}
		})
	}
}

func TestUsageReportsNoUserWithoutAToken(t *testing.T) {
	t.Parallel()
	log := &usageLog{}
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{Recorder: log, UserID: middleware.UserIDRaw})

	_, _ = callThrough(t, m, "echo", &mcp.CallToolResult{})

	if got := log.only(t); got.User != "" {
		t.Errorf("user = %q", got.User)
	}
}

func TestUsageRecorderFuncIsARecorder(t *testing.T) {
	t.Parallel()
	var got middleware.Usage
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{
		Recorder: middleware.UsageRecorderFunc(func(_ context.Context, u middleware.Usage) { got = u }),
		UserID:   middleware.UserIDOmit,
	})

	_, _ = callThrough(t, m, "echo", &mcp.CallToolResult{})

	if got.Name != "echo" {
		t.Errorf("recorded %+v", got)
	}
}

func TestNewUsageMiddlewarePanicsOnBadSettings(t *testing.T) {
	t.Parallel()
	tests := map[string]middleware.UsageOptions{
		"no recorder":           {UserIDSalt: []byte("s")},
		"hashed without a salt": {Recorder: &usageLog{}},
		"unknown mode":          {Recorder: &usageLog{}, UserID: "plain"},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			middleware.NewUsageMiddleware(opts)
		})
	}
}
