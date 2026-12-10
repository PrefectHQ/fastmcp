package fastmcp_test

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// runWithEnv serves a server configured by vars on a loopback listener, and
// returns the URL it serves at.
func runWithEnv(t *testing.T, vars map[string]string, opts ...fastmcp.RunOption) string {
	t.Helper()
	logs := newLogRecorder()
	s := fastmcp.New("web", withTestStateKey(), logs.logger(), env(vars))
	done := runInBackground(t.Context(), s, append([]fastmcp.RunOption{fastmcp.WithListener(listen(t))}, opts...)...)
	return logs.servingURL(t, done)
}

func TestRunReadsHostAndOriginSettingsFromEnvironment(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		vars   map[string]string
		host   string
		header http.Header
		want   int
	}{
		"listed host":       {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["mcp.example.com"]`}, "mcp.example.com", nil, passed},
		"unlisted host":     {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["mcp.example.com"]`}, "evil.example", nil, http.StatusMisdirectedRequest},
		"listed origin":     {map[string]string{"FASTMCP_HTTP_ALLOWED_ORIGINS": `["https://app.example.com"]`}, "localhost", app, passed},
		"unlisted origin":   {map[string]string{"FASTMCP_HTTP_ALLOWED_ORIGINS": `["https://other.example.com"]`}, "localhost", app, http.StatusForbidden},
		"protection off":    {map[string]string{"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "FALSE"}, "evil.example", nil, passed},
		"protection on":     {map[string]string{"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "true"}, "evil.example", nil, http.StatusMisdirectedRequest},
		"protection auto":   {map[string]string{"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "auto"}, "evil.example", nil, http.StatusMisdirectedRequest},
		"empty is unset":    {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": "", "FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": ""}, "evil.example", nil, http.StatusMisdirectedRequest},
		"empty host list":   {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `[]`}, "evil.example", nil, http.StatusMisdirectedRequest},
		"loopback is kept":  {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["mcp.example.com"]`}, "localhost", nil, passed},
		"wildcard hosts":    {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["*.example.com"]`}, "a.example.com", nil, passed},
		"origins and hosts": {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["mcp.example.com"]`, "FASTMCP_HTTP_ALLOWED_ORIGINS": `["https://app.example.com"]`}, "mcp.example.com", app, passed},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := runWithEnv(t, c.vars)
			header := http.Header{}
			for k, v := range c.header {
				header[k] = v
			}

			got := postStatusFor(t, http.DefaultClient, url, c.host, header)

			if got != c.want {
				t.Fatalf("status %d, want %d", got, c.want)
			}
		})
	}
}

func TestHandlerOptionsReplaceHostAndOriginSettingsFromEnvironment(t *testing.T) {
	t.Parallel()
	vars := map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["a.example"]`, "FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "false"}
	url := runWithEnv(t, vars, fastmcp.WithHandlerOptions(fastmcp.AllowedHosts("b.example"), fastmcp.HostOriginProtection(true)))

	listed := postStatusFor(t, http.DefaultClient, url, "b.example", http.Header{})
	replaced := postStatusFor(t, http.DefaultClient, url, "a.example", http.Header{})

	if listed != passed || replaced != http.StatusMisdirectedRequest {
		t.Fatalf("listed host %d, replaced host %d", listed, replaced)
	}
}

func TestRunRejectsUnreadableHostAndOriginSettings(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ variable, value, want string }{
		"hosts not json":        {"FASTMCP_HTTP_ALLOWED_HOSTS", "mcp.example.com", "it must be a JSON array of strings"},
		"hosts not strings":     {"FASTMCP_HTTP_ALLOWED_HOSTS", "[1]", "it must be a JSON array of strings"},
		"hosts null":            {"FASTMCP_HTTP_ALLOWED_HOSTS", "null", "it must be a JSON array of strings"},
		"origins an object":     {"FASTMCP_HTTP_ALLOWED_ORIGINS", `{"a":"b"}`, "it must be a JSON array of strings"},
		"protection not a mode": {"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION", "maybe", "it must be true, false, or auto"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("web", withTestStateKey(), env(map[string]string{c.variable: c.value}))
			ln := listen(t)

			err := s.Run(t.Context(), fastmcp.WithListener(ln))

			want := "fastmcp: " + c.variable + " is " + `"` + strings.ReplaceAll(c.value, `"`, `\"`) + `", but ` + c.want
			if err == nil || err.Error() != want {
				t.Fatalf("got %v, want %s", err, want)
			}
			if _, err := ln.Accept(); err == nil || !strings.Contains(err.Error(), "closed") {
				t.Fatalf("the listener is still open: %v", err)
			}
		})
	}
}

func TestRunRejectsUnreadableSettingsWithoutAListener(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey(), env(map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": "x"}))

	err := s.Run(t.Context(), fastmcp.HTTP("127.0.0.1:0"))

	if err == nil {
		t.Fatal("run accepted an unreadable setting")
	}
}

// warningsBeforeServing counts the warnings Run logs before it announces
// that it is serving.
func warningsBeforeServing(t *testing.T, h logRecorder, done <-chan error) int {
	t.Helper()
	warnings := 0
	for {
		select {
		case r := <-h.records:
			if urlAttr(r) != "" {
				return warnings
			}
			if r.Level == slog.LevelWarn {
				warnings++
			}
		case err := <-done:
			t.Fatalf("run returned %v before serving", err)
		}
	}
}

// publicListener reports a non-loopback address, as a listener bound to a
// network interface does, while accepting connections on loopback.
type publicListener struct{ net.Listener }

func (publicListener) Addr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 8000} }

func TestRunWarnsWhenAPublicBindHasNoHostOrOriginChecks(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []fastmcp.HandlerOption
		want int
	}{
		"no setting":        {nil, 1},
		"a host list":       {[]fastmcp.HandlerOption{fastmcp.AllowedHosts("mcp.example.com")}, 0},
		"explicitly on":     {[]fastmcp.HandlerOption{fastmcp.HostOriginProtection(true)}, 0},
		"explicitly off":    {[]fastmcp.HandlerOption{fastmcp.HostOriginProtection(false)}, 0},
		"an origin list":    {[]fastmcp.HandlerOption{fastmcp.AllowedOrigins()}, 0},
		"explicitly on too": {[]fastmcp.HandlerOption{fastmcp.AllowedHosts(), fastmcp.HostOriginProtection(true)}, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := newLogRecorder()
			s := fastmcp.New("web", withTestStateKey(), logs.logger())
			ctx, cancel := context.WithCancel(t.Context())
			done := runInBackground(ctx, s, fastmcp.WithListener(publicListener{listen(t)}), fastmcp.WithHandlerOptions(c.opts...))
			got := warningsBeforeServing(t, logs, done)
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}

			if got != c.want {
				t.Fatalf("got %d warnings, want %d", got, c.want)
			}
		})
	}
}

// wildcardListener listens on every interface, as a container does.
func wildcardListener(t *testing.T) (net.Listener, string) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return ln, port
}

// TestRunOnAWildcardBindChecksOnlyTheOriginByDefault connects over
// loopback, as a same-host proxy or a sidecar does, with the public Host.
func TestRunOnAWildcardBindChecksOnlyTheOriginByDefault(t *testing.T) {
	t.Parallel()
	auto := map[string]string{"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "auto"}
	cases := map[string]struct {
		vars   map[string]string
		host   string
		origin string
		want   int
	}{
		"proxied host":        {nil, "api.example.com", "", passed},
		"own origin":          {nil, "api.example.com:443", "https://api.example.com", passed},
		"foreign origin":      {nil, "api.example.com", "https://evil.example", http.StatusForbidden},
		"other port":          {nil, "localhost:8000", "http://localhost:3000", http.StatusForbidden},
		"rebinding with auto": {auto, "evil.example", "http://evil.example", http.StatusMisdirectedRequest},
		"loopback with auto":  {auto, "localhost", "", passed},
		"hosts listed":        {map[string]string{"FASTMCP_HTTP_ALLOWED_HOSTS": `["a.example"]`}, "evil.example", "", http.StatusMisdirectedRequest},
		"protection off":      {map[string]string{"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "false"}, "evil.example", "http://other.example", passed},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ln, _ := wildcardListener(t)
			logs := newLogRecorder()
			s := fastmcp.New("web", withTestStateKey(), logs.logger(), env(c.vars))
			done := runInBackground(t.Context(), s, fastmcp.WithListener(ln))
			url := strings.Replace(logs.servingURL(t, done), "0.0.0.0", "127.0.0.1", 1)
			header := http.Header{}
			if c.origin != "" {
				header.Set("Origin", c.origin)
			}

			got := postStatusFor(t, http.DefaultClient, url, c.host, header)

			if got != c.want {
				t.Fatalf("status %d, want %d", got, c.want)
			}
		})
	}
}

func TestOriginMustMatchHostWhenNoOriginsAreListed(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts   []fastmcp.HandlerOption
		origin string
		want   int
	}{
		"same host":      {nil, "http://localhost", passed},
		"cross origin":   {nil, "https://evil.example", http.StatusForbidden},
		"listed origin":  {[]fastmcp.HandlerOption{fastmcp.AllowedOrigins("https://app.example.com")}, "https://app.example.com", passed},
		"protection off": {[]fastmcp.HandlerOption{fastmcp.HostOriginProtection(false)}, "https://evil.example", passed},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			web := httptest.NewServer(fastmcp.New("web", withTestStateKey()).Handler(c.opts...))
			t.Cleanup(web.Close)

			got := postStatusFor(t, web.Client(), web.URL, "localhost", http.Header{"Origin": {c.origin}})

			if got != c.want {
				t.Fatalf("status %d, want %d", got, c.want)
			}
		})
	}
}

func TestHandlerOnAPublicAddressRefusesACrossOriginRequest(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		origin string
		want   int
	}{
		"cross origin": {"https://evil.example", http.StatusForbidden},
		"same origin":  {"https://mcp.example.com", passed},
		"no origin":    {"", passed},
	}
	h := fastmcp.New("web", withTestStateKey()).Handler()
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://mcp.example.com/", strings.NewReader(`{}`))
			local := &net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 8000}
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(local)))
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, req)

			if rec.Code != c.want {
				t.Fatalf("status %d, want %d", rec.Code, c.want)
			}
		})
	}
}
