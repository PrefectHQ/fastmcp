package fastmcp_test

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestTheEndpointAnswersOtherMethodsWith405BeforeTheBearerCheck(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(notesTokens())))
	t.Cleanup(web.Close)
	cases := map[string]int{
		http.MethodGet:     http.StatusMethodNotAllowed,
		http.MethodPut:     http.StatusMethodNotAllowed,
		http.MethodPatch:   http.StatusMethodNotAllowed,
		http.MethodHead:    http.StatusMethodNotAllowed,
		http.MethodOptions: http.StatusMethodNotAllowed,
		http.MethodDelete:  http.StatusUnauthorized,
		http.MethodPost:    http.StatusUnauthorized,
	}
	for method, want := range cases {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), method, web.URL, nil)
			if err != nil {
				t.Fatal(err)
			}

			got := send(t, req)

			if got.StatusCode != want || want == http.StatusMethodNotAllowed && got.Header.Get("Allow") != "POST" {
				t.Fatalf("got %d, Allow %q", got.StatusCode, got.Header.Get("Allow"))
			}
		})
	}
}

func TestADeleteReachesTheSDKWhichServesNoSessions(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(fastmcp.New("web", withTestStateKey()).Handler())
	t.Cleanup(web.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, web.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got := send(t, req); got.StatusCode != http.StatusMethodNotAllowed || got.Header.Get("Allow") != "POST" {
		t.Fatalf("got %d, Allow %q", got.StatusCode, got.Header.Get("Allow"))
	}
}

// postBody sends body to url as a client of 2026-07-28 sends a message,
// with header added.
func postBody(t *testing.T, url, body string, header http.Header) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	for name, values := range header {
		req.Header[name] = values
	}
	return send(t, req)
}

func TestTheEndpointRefusesABodyOverTheLimit(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(fastmcp.New("web", withTestStateKey()).Handler(fastmcp.MaxRequestBodyBytes(16)))
	t.Cleanup(web.Close)
	cases := map[string]struct {
		body string
		want int
	}{
		"at the limit":   {strings.Repeat(" ", 14) + "{}", http.StatusBadRequest},
		"over the limit": {strings.Repeat(" ", 15) + "{}", http.StatusRequestEntityTooLarge},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := postBody(t, web.URL, c.body, nil)

			if got.StatusCode != c.want {
				t.Fatalf("got %d %q", got.StatusCode, got.body)
			}
		})
	}
}

func TestMaxRequestBodyBytesPanicsWithoutAPositiveLimit(t *testing.T) {
	t.Parallel()
	cases := map[string]int64{"zero": 0, "negative": -1}
	for name, n := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()

			fastmcp.MaxRequestBodyBytes(n)
		})
	}
}

// notificationBodies holds a notification of each kind a client sends.
var notificationBodies = map[string]string{
	"notifications/progress":           `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"t","progress":1}}`,
	"notifications/cancelled":          `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
	"notifications/roots/list_changed": `{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`,
	"notifications/initialized":        `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
}

// watchedEndpoint serves a server whose middleware reports each message on
// the returned channel.
func watchedEndpoint(t *testing.T, opts ...fastmcp.HandlerOption) (string, chan string) {
	t.Helper()
	watcher := notificationWatcher{seen: make(chan string, 4)}
	web := httptest.NewServer(newStocked(fastmcp.WithMiddleware(watcher)).Handler(opts...))
	t.Cleanup(web.Close)
	return web.URL, watcher.seen
}

// listToolsBody is a tools/list request from a client of 2026-07-28.
const listToolsBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}}}`

// seenOnce reads what the middleware saw for a POST of a notification,
// which runs after the client has its 202, and then what it saw for a
// request posted after it, which a second delivery would come before.
func seenOnce(t *testing.T, url string, seen chan string) []string {
	t.Helper()
	first := <-seen
	postBody(t, url, listToolsBody, http.Header{"Mcp-Method": {"tools/list"}})
	return []string{first, <-seen}
}

func TestANotificationOverHTTPReachesTheMiddlewareOnce(t *testing.T) {
	t.Parallel()
	for method, body := range notificationBodies {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			url, seen := watchedEndpoint(t)

			got := postBody(t, url, body, nil)

			if saw := seenOnce(t, url, seen); got.StatusCode != http.StatusAccepted || saw[0] != "notification "+method || saw[1] != "request tools/list" {
				t.Fatalf("got %d, and the middleware saw %q", got.StatusCode, saw)
			}
		})
	}
}

func TestANotificationTheEndpointRefusesRunsNoMiddleware(t *testing.T) {
	t.Parallel()
	progress := notificationBodies["notifications/progress"]
	cases := map[string]struct {
		body   string
		header http.Header
		want   int
	}{
		"unknown method":     {`{"jsonrpc":"2.0","method":"notifications/unknown"}`, nil, http.StatusBadRequest},
		"wrong Accept":       {progress, http.Header{"Accept": {"application/json"}}, http.StatusBadRequest},
		"params of one type": {`{"jsonrpc":"2.0","method":"notifications/progress","params":5}`, nil, http.StatusAccepted},
		"not JSON":           {`notifications`, nil, http.StatusBadRequest},
		"no bearer token":    {progress, http.Header{"Authorization": nil}, http.StatusUnauthorized},
		"foreign Host":       {progress, http.Header{"Host": {"evil.example"}}, http.StatusMisdirectedRequest},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url, seen := watchedEndpoint(t, fastmcp.Auth(notesTokens()))
			header := http.Header{"Authorization": {"Bearer good"}}
			for k, v := range c.header {
				header[k] = v
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header = http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}}
			for k, v := range header {
				req.Header[k] = v
			}
			req.Host = cmp.Or(header.Get("Host"), req.Host)

			got := send(t, req)

			if got.StatusCode != c.want || len(seen) != 0 {
				t.Fatalf("got %d %q, and the middleware saw %d messages", got.StatusCode, got.body, len(seen))
			}
		})
	}
}

func TestANotificationWithANullIDReachesTheMiddlewareOnce(t *testing.T) {
	t.Parallel()
	url, seen := watchedEndpoint(t)

	got := postBody(t, url, `{"jsonrpc":"2.0","id":null,"method":"notifications/progress","params":{"progressToken":"t","progress":1}}`, nil)

	if saw := seenOnce(t, url, seen); got.StatusCode != http.StatusAccepted || saw[0] != "notification notifications/progress" || saw[1] != "request tools/list" {
		t.Fatalf("got %d, and the middleware saw %q", got.StatusCode, saw)
	}
}

// heldNotifications holds each notification until release closes, then
// reports whether its context had ended.
type heldNotifications struct {
	fastmcp.BaseMiddleware
	release chan struct{}
	ended   chan error
}

func (m heldNotifications) OnNotification(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	<-m.release
	m.ended <- ctx.Err()
	return next(ctx, method, req)
}

func TestTheClientHasIts202BeforeTheNotificationHooksRun(t *testing.T) {
	t.Parallel()
	held := heldNotifications{release: make(chan struct{}), ended: make(chan error, 1)}
	web := httptest.NewServer(newStocked(fastmcp.WithMiddleware(held)).Handler())
	t.Cleanup(web.Close)

	got := postBody(t, web.URL, notificationBodies["notifications/progress"], nil)
	close(held.release)

	if err := <-held.ended; got.StatusCode != http.StatusAccepted || err != nil {
		t.Fatalf("got %d, and the hook's context ended with %v", got.StatusCode, err)
	}
}

// requestWatcher reports what a notification's context carries.
type requestWatcher struct {
	fastmcp.BaseMiddleware
	seen chan string
}

func (m requestWatcher) OnNotification(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	token, _ := fastmcp.AccessToken(ctx)
	m.seen <- fastmcp.Transport(ctx) + " " + fastmcp.Headers(ctx).Get("X-Trace") + " " + token.Subject + " " + fastmcp.HTTPVersion(ctx)
	return next(ctx, method, req)
}

func TestANotificationHookSeesTheHTTPRequest(t *testing.T) {
	t.Parallel()
	watcher := requestWatcher{seen: make(chan string, 1)}
	web := httptest.NewServer(newStocked(fastmcp.WithMiddleware(watcher)).Handler(fastmcp.Auth(notesTokens())))
	t.Cleanup(web.Close)

	postBody(t, web.URL, notificationBodies["notifications/progress"],
		http.Header{"Authorization": {"Bearer good"}, "X-Trace": {"abc"}})

	if got := <-watcher.seen; got != "streamable-http abc user-1 1.1" {
		t.Fatalf("got %q", got)
	}
}

// signaledTelemetry reports each request and route it records on a
// channel, once it has run.
type signaledTelemetry struct{ seen chan string }

func (t signaledTelemetry) Request(ctx context.Context, _ *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	t.seen <- "request " + method + " " + fastmcp.Transport(ctx)
	return res, err
}

func (t signaledTelemetry) Route(ctx context.Context, _ *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	t.seen <- "route " + method
	return res, err
}

func TestANotificationOverHTTPIsRecordedByTheServersTelemetry(t *testing.T) {
	t.Parallel()
	telemetry := signaledTelemetry{seen: make(chan string, 4)}
	web := httptest.NewServer(newStocked(fastmcp.WithTelemetry(telemetry)).Handler())
	t.Cleanup(web.Close)

	postBody(t, web.URL, notificationBodies["notifications/progress"], nil)

	got := []string{<-telemetry.seen, <-telemetry.seen}
	if want := []string{"route notifications/progress", "request notifications/progress streamable-http"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// failingNotifications fails every notification.
type failingNotifications struct{ fastmcp.BaseMiddleware }

func (failingNotifications) OnNotification(context.Context, string, mcp.Request, mcp.MethodHandler) (mcp.Result, error) {
	return nil, errors.New("hook failed")
}

func TestAFailingNotificationHookIsLogged(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	web := httptest.NewServer(newStocked(logs.logger(), fastmcp.WithMiddleware(failingNotifications{})).Handler())
	t.Cleanup(web.Close)

	got := postBody(t, web.URL, notificationBodies["notifications/progress"], nil)

	logs.waitFor(t, nil, "fastmcp: a notification's middleware failed")

	if got.StatusCode != http.StatusAccepted {
		t.Fatalf("got %d", got.StatusCode)
	}
}

func TestAMountedToolsHeaderMismatchGets400AsALocalOnesDoes(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "deploy", func(context.Context, regionArgs) (string, error) { return "deployed", nil })
	main := fastmcp.New("web", withTestStateKey())
	main.Mount(child)
	web := httptest.NewServer(main.Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct {
		header http.Header
		status int
		body   string
	}{
		"matching header":  {http.Header{"Mcp-Param-Region": {"us-west1"}}, http.StatusOK, "deployed"},
		"mismatched value": {http.Header{"Mcp-Param-Region": {"eu-west1"}}, http.StatusBadRequest, `{"jsonrpc":"2.0","id":1,"error":{"code":-32020,`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status, body := callWithHeaders(t, web.URL, c.header)

			if status != c.status || !strings.Contains(body, c.body) {
				t.Fatalf("got %d %s", status, body)
			}
		})
	}
}

func TestRunEndsListenStreamsWhenItShutsDown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	s := fastmcp.New("web", withTestStateKey(), quiet())
	acked := listenAcks(s)
	ln := listen(t)
	done := runInBackground(ctx, s, fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(time.Hour))
	got := events(make(chan string, 16))
	c := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, got.options())
	transport := &mcp.StreamableClientTransport{Endpoint: "http://" + ln.Addr().String() + "/mcp", MaxRetries: -1, HTTPClient: ownClient(t)}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	<-acked

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("got %v", err)
	}
}
