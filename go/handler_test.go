package fastmcp_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// withTestStateKey gives a server a fixed request state secret, so it does
// not warn about a random one.
func withTestStateKey() fastmcp.ServerOption {
	return fastmcp.WithStateKey([]byte(strings.Repeat("k", 32)))
}

// withRandomStateKey leaves a server without a request state secret, even
// when the process environment sets FASTMCP_REQUEST_STATE_KEY.
func withRandomStateKey() fastmcp.ServerOption {
	return fastmcp.WithEnv(func(string) string { return "" })
}

// connectHTTP connects a raw SDK client pinned to 2026-07-28 to the MCP
// endpoint at url, and closes the session when the test ends.
func connectHTTP(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// logRecorder is a slog handler that keeps every record, so a test can read
// what the server logged.
type logRecorder struct{ records chan slog.Record }

func newLogRecorder() logRecorder { return logRecorder{records: make(chan slog.Record, 64)} }

func (h logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (h logRecorder) Handle(_ context.Context, r slog.Record) error {
	h.records <- r
	return nil
}

func (h logRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h logRecorder) WithGroup(string) slog.Handler { return h }

func (h logRecorder) logger() fastmcp.ServerOption {
	return fastmcp.WithLogger(slog.New(h))
}

// warnings counts the warnings recorded so far. Call it only after the
// server has stopped logging.
func (h logRecorder) warnings() int {
	n := 0
	for range len(h.records) {
		if r := <-h.records; r.Level == slog.LevelWarn {
			n++
		}
	}
	return n
}

func TestHandlerServesStatelessHTTP(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey())
	addNoopTool(s, "noop")
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	cs := connectHTTP(t, web.URL)

	got, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if cs.InitializeResult().ProtocolVersion != "2026-07-28" || len(got.Tools) != 1 {
		t.Fatalf("protocol %q, tools %+v", cs.InitializeResult().ProtocolVersion, got.Tools)
	}
}

// postStatus posts a tools/list request to url with header and returns the
// response status.
func postStatus(t *testing.T, client *http.Client, url string, header http.Header) int {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// inspector is what a browser sends for the MCP Inspector served from
// another localhost port.
var inspector = http.Header{"Origin": {"http://localhost:6274"}, "Sec-Fetch-Site": {"same-site"}}

func TestHandlerAcceptsTrustedOrigin(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey())
	web := httptest.NewServer(s.Handler(fastmcp.TrustedOrigins("http://localhost:6274")))
	t.Cleanup(web.Close)

	got := postStatus(t, web.Client(), web.URL, inspector)

	// The request passed the origin check; the SDK refuses it for its
	// missing MCP headers.
	if got == http.StatusForbidden {
		t.Fatalf("status %d", got)
	}
}

func TestRunAcceptsTrustedOrigin(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger())
	ln := listen(t)
	done := runInBackground(t.Context(), s, fastmcp.WithListener(ln),
		fastmcp.WithHandlerOptions(fastmcp.TrustedOrigins("http://localhost:6274")))

	got := postStatus(t, http.DefaultClient, logs.servingURL(t, done), inspector)

	if got == http.StatusForbidden {
		t.Fatalf("status %d", got)
	}
}

func TestTrustedOriginsPanicsOnAnInvalidOrigin(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey())

	got := recovered(func() { s.Handler(fastmcp.TrustedOrigins("localhost:6274/path")) })

	if got != `fastmcp: trusted origin "localhost:6274/path": invalid origin "localhost:6274/path": host is required` {
		t.Fatalf("got %v", got)
	}
}

func TestHandlerRefusesCrossOriginPost(t *testing.T) {
	t.Parallel()
	cases := map[string]http.Header{
		"fetch metadata": {"Sec-Fetch-Site": {"cross-site"}},
		"origin":         {"Origin": {"https://attacker.example"}},
	}
	web := httptest.NewServer(fastmcp.New("web", withTestStateKey()).Handler())
	t.Cleanup(web.Close)
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, web.URL, body)
			if err != nil {
				t.Fatal(err)
			}
			req.Header = header

			resp, err := web.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("status %d", resp.StatusCode)
			}
		})
	}
}

func TestHandlerWarnsOnceAboutRandomStateKey(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withRandomStateKey(), logs.logger())
	web := httptest.NewServer(s.Handler())
	cs := connectHTTP(t, web.URL)
	if _, err := cs.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	web.Close()

	if got := logs.warnings(); got != 1 {
		t.Fatalf("got %d warnings", got)
	}
}

func TestHandlerDoesNotWarnWithStateKey(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger())

	s.Handler()

	if got := logs.warnings(); got != 0 {
		t.Fatalf("got %d warnings", got)
	}
}
