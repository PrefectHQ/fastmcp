package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// say returns a handler that answers text.
func say(text string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }
}

// routed returns a server with a private route at /health and a public one
// at /status.
func routed(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("web", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, opts...)...)
	s.HandleFunc("/health", say("ok"))
	s.HandleFunc("/status", say("up"), fastmcp.PublicRoute())
	return s
}

// served serves what s.Routes(opts...) returns on a loopback address.
func served(t *testing.T, s *fastmcp.Server, opts ...fastmcp.HandlerOption) string {
	t.Helper()
	routes, err := s.Routes(opts...)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(routes)
	t.Cleanup(web.Close)
	return web.URL
}

// request sends method to url with header added, and the Host header host
// when it is not empty.
func request(t *testing.T, method, url, host string, header http.Header) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	if host != "" {
		req.Host = host
	}
	return send(t, req)
}

func TestRunServesARouteBesideTheEndpoint(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := routed(logs.logger())
	done := runInBackground(t.Context(), s, fastmcp.WithListener(listen(t)))
	base := strings.TrimSuffix(logs.servingURL(t, done), "/mcp")
	cases := map[string]struct {
		path   string
		status int
		body   string
	}{
		"route":        {"/health", http.StatusOK, "ok"},
		"other path":   {"/healthz", http.StatusNotFound, "404 page not found\n"},
		"longer path":  {"/health/deep", http.StatusNotFound, "404 page not found\n"},
		"the endpoint": {"/mcp", http.StatusMethodNotAllowed, "Method Not Allowed\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := request(t, http.MethodGet, base+c.path, "", nil)

			if got.StatusCode != c.status || got.body != c.body {
				t.Fatalf("got %d %q", got.StatusCode, got.body)
			}
		})
	}
}

func TestARouteNeedsNoBearerTokenButTheEndpointDoes(t *testing.T) {
	t.Parallel()
	s := routed(fastmcp.WithAuth(notesTokens()))
	routes := served(t, s)
	endpoint := httptest.NewServer(s.Handler())
	t.Cleanup(endpoint.Close)

	route := request(t, http.MethodGet, routes+"/health", "", nil)
	mcp := request(t, http.MethodPost, endpoint.URL, "", nil)

	if route.StatusCode != http.StatusOK || mcp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("route %d, endpoint %d", route.StatusCode, mcp.StatusCode)
	}
}

func TestARouteGetsTheEndpointsHostAndOriginChecks(t *testing.T) {
	t.Parallel()
	url := served(t, routed())
	cases := map[string]struct {
		method, path, host, origin string
		want                       int
	}{
		"loopback host":          {http.MethodGet, "/health", "localhost", "", http.StatusOK},
		"other host":             {http.MethodGet, "/health", "evil.example", "", http.StatusMisdirectedRequest},
		"other origin":           {http.MethodGet, "/health", "localhost", "https://app.example.com", http.StatusForbidden},
		"public route, rebound":  {http.MethodGet, "/status", "evil.example", "http://evil.example", http.StatusMisdirectedRequest},
		"public route, loopback": {http.MethodGet, "/status", "localhost", "https://app.example.com", http.StatusForbidden},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{}
			if c.origin != "" {
				header.Set("Origin", c.origin)
			}

			got := request(t, c.method, url+c.path, c.host, header)

			if got.StatusCode != c.want {
				t.Fatalf("got %d", got.StatusCode)
			}
		})
	}
}

// TestOnAPublicBindOnlyReadingAPublicRouteIsOpenToAnotherOrigin connects
// over loopback to a server bound to every interface, with the public
// Host, as a same-host proxy does.
func TestOnAPublicBindOnlyReadingAPublicRouteIsOpenToAnotherOrigin(t *testing.T) {
	t.Parallel()
	ln, port := wildcardListener(t)
	logs := newLogRecorder()
	done := runInBackground(t.Context(), routed(logs.logger()), fastmcp.WithListener(ln))
	logs.servingURL(t, done)
	cases := map[string]struct {
		method, path string
		want         int
	}{
		"read a public route":  {http.MethodGet, "/status", http.StatusOK},
		"head a public route":  {http.MethodHead, "/status", http.StatusOK},
		"write a public route": {http.MethodPost, "/status", http.StatusForbidden},
		"read a private route": {http.MethodGet, "/health", http.StatusForbidden},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := request(t, c.method, "http://127.0.0.1:"+port+c.path, "api.example.com", http.Header{"Origin": {"https://app.example.com"}})

			if got.StatusCode != c.want {
				t.Fatalf("got %d", got.StatusCode)
			}
		})
	}
}

func TestARouteThatCannotBeServedPanics(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"no slash":       "health",
		"method":         "GET /health",
		"colon capture":  "/items/:id",
		"star capture":   "/files/*rest",
		"brace capture":  "/items/{id}",
		"taken":          "/health",
		"taken, slashed": "/health/",
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := routed()
			defer func() {
				if p := recover(); p == nil || !strings.HasPrefix(fmt.Sprint(p), fmt.Sprintf("fastmcp: route %q: ", path)) {
					t.Fatalf("got %v", p)
				}
			}()

			s.HandleFunc(path, say("x"))
		})
	}
}

func TestANilRouteHandlerPanics(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*fastmcp.Server){
		"Handle":     func(s *fastmcp.Server) { s.Handle("/x", nil) },
		"HandleFunc": func(s *fastmcp.Server) { s.HandleFunc("/x", nil) },
	}
	for name, add := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if p := recover(); p != "fastmcp: "+name+": the handler is nil" {
					t.Fatalf("got %v", p)
				}
			}()

			add(fastmcp.New("web"))
		})
	}
}

func TestARouteAtAnotherRoutesPathIsAnError(t *testing.T) {
	t.Parallel()
	card := fastmcp.WithServerCard(fastmcp.ServerCardConfig{Name: "com.example/web", Description: "A web server."})
	cases := map[string]struct {
		path string
		opts []fastmcp.ServerOption
		want string
	}{
		"the endpoint":               {"/mcp", nil, "the MCP endpoint has this path"},
		"the endpoint with a slash":  {"/mcp/", nil, "the MCP endpoint has this path"},
		"the card":                   {"/mcp/server-card", []fastmcp.ServerOption{card}, "the MCP endpoint's Server Card has this path"},
		"the card with a slash":      {"/mcp/server-card/", []fastmcp.ServerOption{card}, "the MCP endpoint's Server Card has this path"},
		"an auth route":              {"/.well-known/oauth-protected-resource/mcp", []fastmcp.ServerOption{fastmcp.WithAuth(notesTokens())}, "an auth provider route has this path"},
		"the card's path, no card":   {"/mcp/server-card", nil, ""},
		"the root beside a /mcp one": {"/", nil, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("web", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, c.opts...)...)
			s.HandleFunc(c.path, say("x"))

			stopped, stop := context.WithCancel(t.Context())
			stop()

			_, err := s.Routes()
			runErr := s.Run(stopped, fastmcp.WithListener(listen(t)))

			want := fmt.Sprintf("fastmcp: route %q: %s", c.path, c.want)
			if c.want == "" && (err != nil || runErr != nil) || c.want != "" && (err == nil || err.Error() != want || runErr == nil || runErr.Error() != want) {
				t.Fatalf("got %v and %v", err, runErr)
			}
		})
	}
}

func TestAMountedServersRoutesAreServedAndTheParentsWin(t *testing.T) {
	t.Parallel()
	grandchild := fastmcp.New("grandchild")
	grandchild.HandleFunc("/deep", say("grandchild"))
	child := fastmcp.New("child")
	child.HandleFunc("/health", say("child"))
	child.HandleFunc("/child", say("child"))
	child.Mount(grandchild, fastmcp.WithNamespace("g"))
	parent := routed()
	parent.Mount(child)
	url := served(t, parent)
	cases := map[string]string{"/health": "ok", "/child": "child", "/deep": "grandchild"}
	for path, want := range cases {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			got := request(t, http.MethodGet, url+path, "", nil)

			if got.body != want {
				t.Fatalf("got %d %q", got.StatusCode, got.body)
			}
		})
	}
}

func TestTheBodyLimitAppliesToARoutesHandler(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey())
	s.HandleFunc("/hook", func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	})
	url := served(t, s, fastmcp.MaxRequestBodyBytes(8))
	cases := map[string]struct {
		body string
		want int
	}{
		"within the limit": {"12345678", http.StatusOK},
		"over the limit":   {"123456789", http.StatusRequestEntityTooLarge},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/hook", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}

			if got := send(t, req); got.StatusCode != c.want {
				t.Fatalf("got %d", got.StatusCode)
			}
		})
	}
}

func TestTheBodyLimitAppliesToTheAuthRoutes(t *testing.T) {
	t.Parallel()
	provider := notesTokens()
	provider.routes = append(provider.routes, fastmcp.AuthRoute{Path: "/token", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	})})
	url := served(t, fastmcp.New("web", withTestStateKey(), fastmcp.WithAuth(provider)), fastmcp.MaxRequestBodyBytes(2))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/token", strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}

	if got := send(t, req); got.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d", got.StatusCode)
	}
}
