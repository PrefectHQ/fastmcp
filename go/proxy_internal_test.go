package fastmcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBackendHeadersGoOnlyToTheBackendsOrigin(t *testing.T) {
	t.Parallel()
	// The server answers with the X-Tenant header it received.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen", r.Header.Get("X-Tenant"))
	}))
	t.Cleanup(srv.Close)
	headers := http.Header{"X-Tenant": {"acme"}}
	cases := map[string]struct {
		origin string
		want   string
	}{
		"the backend's":  {originOf(srv.URL), "acme"},
		"another origin": {originOf("http://elsewhere.example"), ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := withBackendHeaders(nil, tc.origin, headers)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if got := res.Header.Get("X-Seen"); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// bodyOf is a transport that answers every request with status, a body
// of size bytes, and contentType.
type bodyOf struct {
	status      int
	contentType string
	size        int
}

func (b bodyOf) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: b.status,
		Header:     http.Header{"Content-Type": {b.contentType}},
		Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", b.size))),
	}, nil
}

// Every response body is limited, an error page included, except a
// successful event stream, whose events MaxEventSize limits one by one.
func TestAProxyLimitsEveryBackendResponseBody(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		res  bodyOf
		want error
	}{
		"JSON at the limit":         {bodyOf{200, "application/json", maxBackendMessage}, nil},
		"JSON past the limit":       {bodyOf{200, "application/json", maxBackendMessage + 1}, errBackendMessageTooLarge},
		"an error page":             {bodyOf{400, "text/plain", maxBackendMessage + 1}, errBackendMessageTooLarge},
		"no content type":           {bodyOf{502, "", maxBackendMessage + 1}, errBackendMessageTooLarge},
		"a failed event stream":     {bodyOf{500, "text/event-stream", maxBackendMessage + 1}, errBackendMessageTooLarge},
		"a successful event stream": {bodyOf{200, "text/event-stream", maxBackendMessage + 1}, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://backend.example/mcp", nil)
			res, err := limitedBodies{next: c.res}.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			_, err = io.ReadAll(res.Body)
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestOriginOfAURLWithoutAHost(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "not a url", "%"} {
		if got := originOf(raw); got != "" {
			t.Fatalf("originOf(%q) = %q", raw, got)
		}
	}
}

func TestAListCacheKeepsTheNewerOfTwoReads(t *testing.T) {
	t.Parallel()
	var c listCache[mcp.Tool]
	older, _ := c.begin()
	newer, _ := c.begin()
	c.put(newer, []*mcp.Tool{{Name: "new"}})
	c.put(older, []*mcp.Tool{{Name: "old"}})
	got, fresh := c.get(defaultProxyCacheTTL)
	if !fresh || got[0].Name != "new" {
		t.Fatalf("got %v, %v", got, fresh)
	}
}

func TestLogTextReadsWhatABackendLogs(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		data any
		want string
	}{
		"a FastMCP message": {map[string]any{"msg": "hello", "extra": 1}, "hello"},
		"another object":    {map[string]any{"n": 1}, `{"n":1}`},
		"text":              {"plain", "plain"},
		"a number":          {7.0, "7"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := logText(tc.data); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// detachedFront returns a detached request context whose log records go
// to buf at levels from lowest up.
func detachedFront(buf *bytes.Buffer, lowest slog.Level, progress *[]string) context.Context {
	return Detach(context.Background(), RequestSnapshot{Meta: map[string]any{"progressToken": "p"}}, RequestSink{
		Log: slog.NewTextHandler(buf, &slog.HandlerOptions{Level: lowest}),
		Progress: func(_ context.Context, _, _ float64, message string) {
			*progress = append(*progress, message)
		},
	})
}

func TestABackendSessionForwardsToADetachedRequest(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	var progress []string
	b := &backendSession{}
	f := b.enter(detachedFront(&buf, slog.LevelInfo, &progress))
	b.forwardRaw("notifications/message", []byte(`{"level":"debug","data":"hidden"}`))
	b.forwardRaw("notifications/message", []byte(`{"level":"warning","data":"shown"}`))
	b.forwardRaw("notifications/progress", []byte(`{"progressToken":"`+f.token+`","progress":1,"message":"half"}`))
	b.forwardRaw("notifications/progress", []byte(`{"progressToken":"another","progress":2,"message":"lost"}`))
	if !strings.Contains(buf.String(), "shown") || strings.Contains(buf.String(), "hidden") || !reflect.DeepEqual(progress, []string{"half"}) {
		t.Fatalf("logged %q, progress %q", buf.String(), progress)
	}
}

func TestABackendSessionDropsWhatNoRequestCanTake(t *testing.T) {
	t.Parallel()
	cases := map[string]context.Context{
		"no request":           nil,
		"outside a request":    context.Background(),
		"a sink without a log": Detach(context.Background(), RequestSnapshot{}, RequestSink{}),
	}
	for name, front := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := &backendSession{}
			if front != nil {
				b.enter(front)
			}
			forwarded := []bool{
				b.forwardRaw("notifications/message", []byte(`{"level":"error","data":"x"}`)),
				b.forwardRaw("notifications/progress", []byte(`{"progressToken":"t","progress":1}`)),
				b.forwardRaw("notifications/resources/updated", []byte(`{}`)),
			}
			if !reflect.DeepEqual(forwarded, []bool{true, true, false}) {
				t.Fatalf("got %v", forwarded)
			}
		})
	}
}

func TestResultMetaKeepsWhatIsNotTheConnections(t *testing.T) {
	t.Parallel()
	got := resultMeta(mcp.Meta{"keep": 1, mcp.MetaKeyServerInfo: "backend", mcp.MetaKeyProtocolVersion: protocolVersion})
	if !reflect.DeepEqual(got, mcp.Meta{"keep": 1}) {
		t.Fatalf("got %v", got)
	}
}
