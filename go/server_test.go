package fastmcp_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// connectAt connects a raw SDK client that asks for the given protocol
// version, and closes the session when the test ends.
func connectAt(t *testing.T, s *fastmcp.Server, version string) (*mcp.ClientSession, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: version})
	if cs != nil {
		t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

func connect(t *testing.T, s *fastmcp.Server) *mcp.ClientSession {
	t.Helper()
	cs, err := connectAt(t, s, "2026-07-28")
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func addNoopTool(s *fastmcp.Server, name string) {
	s.MCP().AddTool(&mcp.Tool{Name: name, InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
}

func TestEmptyServerAnswersDiscover(t *testing.T) {
	t.Parallel()
	cs := connect(t, fastmcp.New("empty"))

	got := cs.InitializeResult()

	if got.ProtocolVersion != "2026-07-28" {
		t.Fatalf("protocol version %q", got.ProtocolVersion)
	}
	if got.ServerInfo.Name != "empty" || got.ServerInfo.Version != fastmcp.Version() {
		t.Fatalf("server info %+v", got.ServerInfo)
	}
}

func TestEmptyServerAdvertisesEveryCapability(t *testing.T) {
	t.Parallel()
	cs := connect(t, fastmcp.New("empty"))

	caps := cs.InitializeResult().Capabilities

	//nolint:staticcheck // SA1019: the server still advertises logging
	if caps.Tools == nil || caps.Resources == nil || caps.Prompts == nil || caps.Logging == nil {
		t.Fatalf("capabilities %+v", caps)
	}
}

func TestServerRejectsHandshakeClient(t *testing.T) {
	t.Parallel()

	_, err := connectAt(t, fastmcp.New("modern"), "2025-11-25")

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != mcp.CodeUnsupportedProtocolVersion {
		t.Fatalf("got %v", err)
	}
}

func TestVersionAndInstructionsReachTheClient(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("notes", fastmcp.WithVersion("1.2.3"), fastmcp.WithInstructions("Search first."))

	got := connect(t, s).InitializeResult()

	if got.ServerInfo.Version != "1.2.3" || got.Instructions != "Search first." {
		t.Fatalf("got version %q, instructions %q", got.ServerInfo.Version, got.Instructions)
	}
}

func TestPageSizeLimitsListResults(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("paged", fastmcp.WithPageSize(2))
	addNoopTool(s, "a")
	addNoopTool(s, "b")
	addNoopTool(s, "c")

	got, err := connect(t, s).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(got.Tools) != 2 || got.NextCursor == "" {
		t.Fatalf("got %d tools, cursor %q", len(got.Tools), got.NextCursor)
	}
}

func TestCacheSetsListResultFields(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("cached", fastmcp.WithCache(90*time.Second, "private"))

	got, err := connect(t, s).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if got.TTLMs != 90_000 || got.CacheScope != "private" {
		t.Fatalf("got ttlMs %d, cacheScope %q", got.TTLMs, got.CacheScope)
	}
}

func TestInMemoryConnectsSeparateSessions(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("shared")
	first := connect(t, s)
	second := connect(t, s)

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := second.ListTools(t.Context(), nil); err != nil {
		t.Fatalf("second session after closing the first: %v", err)
	}
}

func recovered(f func()) (r any) {
	defer func() { r = recover() }()
	f()
	return nil
}

func TestNewPanicsOnShortStateKey(t *testing.T) {
	t.Parallel()
	short := strings.Repeat("k", 31)
	cases := map[string]struct {
		opt  fastmcp.ServerOption
		want string
	}{
		"option":      {fastmcp.WithStateKey([]byte(short)), "fastmcp: the request state secret is 31 bytes; it must be at least 32"},
		"environment": {fastmcp.WithEnv(func(key string) string { return map[string]string{"FASTMCP_REQUEST_STATE_KEY": short}[key] }), "fastmcp: the request state secret is 31 bytes; it must be at least 32"},
		// The common mistake WithStateKey([]byte(os.Getenv("KEY"))) with the
		// variable unset must not give each replica its own random key.
		"empty option": {fastmcp.WithStateKey([]byte{}), "fastmcp: the request state secret is 0 bytes; it must be at least 32"},
		"nil option":   {fastmcp.WithStateKey(nil), "fastmcp: the request state secret is 0 bytes; it must be at least 32"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := recovered(func() { fastmcp.New("s", withRandomStateKey(), tc.opt) })

			if got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestServerLoggerIsTheOneWithLoggerSets(t *testing.T) {
	t.Parallel()
	set := slog.New(slog.DiscardHandler)
	cases := map[string]struct {
		opts []fastmcp.ServerOption
		want *slog.Logger
	}{
		"set":     {[]fastmcp.ServerOption{fastmcp.WithLogger(set)}, set},
		"default": {nil, slog.Default()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := fastmcp.New("logs", tc.opts...).Logger(); got != tc.want {
				t.Fatalf("got %p, want %p", got, tc.want)
			}
		})
	}
}
