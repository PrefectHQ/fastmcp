package fastmcp_test

import (
	"context"
	"io"
	"iter"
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
	return connectHTTPWith(t, url, ownClient(t))
}

// connectHTTPWith connects to the MCP endpoint at url with client.
func connectHTTPWith(t *testing.T, url string, client *http.Client) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1, HTTPClient: client}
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

// errors returns the error records kept so far. Call it only after the
// server has stopped logging.
func (h logRecorder) errors() iter.Seq[slog.Record] {
	return func(yield func(slog.Record) bool) {
		for range len(h.records) {
			if r := <-h.records; r.Level == slog.LevelError && !yield(r) {
				return
			}
		}
	}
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

// passed is the status the SDK gives a request that cleared the Host and
// Origin checks, for the Content-Type these tests leave out.
const passed = http.StatusUnsupportedMediaType

// app is what a browser sends for a page served from another origin.
var app = http.Header{"Origin": {"https://app.example.com"}}

func TestHandlerAcceptsAllowedOrigin(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey())
	web := httptest.NewServer(s.Handler(fastmcp.AllowedOrigins("https://app.example.com")))
	t.Cleanup(web.Close)

	got := postStatus(t, web.Client(), web.URL, app)

	// The request passed the origin check; the SDK refuses it for its
	// missing MCP headers.
	if got == http.StatusForbidden {
		t.Fatalf("status %d", got)
	}
}

func TestRunAcceptsAllowedOrigin(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger())
	ln := listen(t)
	done := runInBackground(t.Context(), s, fastmcp.WithListener(ln),
		fastmcp.WithHandlerOptions(fastmcp.AllowedOrigins("https://app.example.com")))

	got := postStatus(t, ownClient(t), logs.servingURL(t, done), app)

	if got == http.StatusForbidden {
		t.Fatalf("status %d", got)
	}
}

// postStatusFor is postStatus with the Host header set to host.
func postStatusFor(t *testing.T, client *http.Client, url, host string, header http.Header) int {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header
	req.Host = host
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestHandlerChecksHostAndOrigin(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts   []fastmcp.HandlerOption
		host   string
		header http.Header
		want   int
	}{
		"loopback name":          {nil, "localhost:8000", nil, passed},
		"other host":             {nil, "evil.example", nil, http.StatusMisdirectedRequest},
		"cross-origin page":      {nil, "localhost", app, http.StatusForbidden},
		"loopback page":          {nil, "localhost", http.Header{"Origin": {"http://localhost:3000"}}, passed},
		"listed host":            {[]fastmcp.HandlerOption{fastmcp.AllowedHosts("mcp.example.com")}, "mcp.example.com:443", nil, passed},
		"wildcard host":          {[]fastmcp.HandlerOption{fastmcp.AllowedHosts("*.example.com")}, "a.example.com", nil, passed},
		"unlisted host":          {[]fastmcp.HandlerOption{fastmcp.AllowedHosts("mcp.example.com")}, "evil.example", nil, http.StatusMisdirectedRequest},
		"empty host list":        {[]fastmcp.HandlerOption{fastmcp.AllowedHosts()}, "evil.example", nil, http.StatusMisdirectedRequest},
		"protection off":         {[]fastmcp.HandlerOption{fastmcp.HostOriginProtection(false)}, "evil.example", app, passed},
		"protection on":          {[]fastmcp.HandlerOption{fastmcp.HostOriginProtection(true)}, "evil.example", nil, http.StatusMisdirectedRequest},
		"origin in host list":    {[]fastmcp.HandlerOption{fastmcp.AllowedHosts("mcp.example.com")}, "mcp.example.com", http.Header{"Origin": {"http://mcp.example.com"}}, passed},
		"origin pattern":         {[]fastmcp.HandlerOption{fastmcp.AllowedOrigins("https://*.example.com")}, "localhost", app, passed},
		"origin not in patterns": {[]fastmcp.HandlerOption{fastmcp.AllowedOrigins("https://other.example.com")}, "localhost", app, http.StatusForbidden},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			web := httptest.NewServer(fastmcp.New("web", withTestStateKey()).Handler(c.opts...))
			t.Cleanup(web.Close)
			header := http.Header{}
			for k, v := range c.header {
				header[k] = v
			}

			got := postStatusFor(t, web.Client(), web.URL, c.host, header)

			if got != c.want {
				t.Fatalf("status %d, want %d", got, c.want)
			}
		})
	}
}

func TestHandlerRefusalBodiesFollowPython(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(fastmcp.New("web", withTestStateKey()).Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct {
		host   string
		header http.Header
		want   string
	}{
		"host":   {"evil.example", http.Header{}, "Misdirected Request"},
		"origin": {"localhost", http.Header{"Origin": {"https://evil.example"}}, "Forbidden Origin"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, web.URL, strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = c.host
			req.Header = c.header

			resp, err := ownClient(t).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)

			if string(body) != c.want {
				t.Fatalf("body %q, want %q", body, c.want)
			}
		})
	}
}

func TestHandlerOnATLSServerComparesOriginsWithHTTPS(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		"https://mcp.example.com": passed,
		"http://mcp.example.com":  http.StatusForbidden,
	}
	for origin, want := range cases {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("web", withTestStateKey())
			web := httptest.NewTLSServer(s.Handler(fastmcp.AllowedHosts("mcp.example.com")))
			t.Cleanup(web.Close)

			got := postStatusFor(t, web.Client(), web.URL, "mcp.example.com", http.Header{"Origin": {origin}})

			if got != want {
				t.Fatalf("status %d, want %d", got, want)
			}
		})
	}
}

func TestHandlerWithoutConnectionAddressChecksNothing(t *testing.T) {
	t.Parallel()
	h := fastmcp.New("web", withTestStateKey()).Handler()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://evil.example/", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusMisdirectedRequest {
		t.Fatalf("status %d", rec.Code)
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
