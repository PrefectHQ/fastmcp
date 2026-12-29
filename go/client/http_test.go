package client_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/client"
)

// headerEcho serves a tool, headers, that returns the named request
// headers of the call that reached it, as "Name: value" lines.
func headerEcho(t *testing.T, names ...string) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "headers", InputSchema: object()}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var lines []string
		for _, name := range names {
			lines = append(lines, name+": "+req.GetExtra().Header.Get(name))
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(lines, "\n")}}}, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(ts.Close)
	return ts
}

func callHeaders(t *testing.T, target mcp.Transport) string {
	t.Helper()
	c, err := client.Connect(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	got, err := client.CallToolAs[string](t.Context(), c, "headers", nil)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestHeadersAndBearerTokenAreSentWithEveryRequest(t *testing.T) {
	t.Parallel()
	ts := headerEcho(t, "Authorization", "X-Team")
	custom := &http.Client{Transport: ts.Client().Transport}
	cases := []struct {
		name string
		opts []client.HTTPOption
		want string
	}{
		{"bearer", []client.HTTPOption{client.WithBearerToken("s3cret")}, "Authorization: Bearer s3cret\nX-Team: "},
		{"header", []client.HTTPOption{client.WithHeader("X-Team", "blue")}, "Authorization: \nX-Team: blue"},
		{"both", []client.HTTPOption{client.WithBearerToken("s3cret"), client.WithHeader("X-Team", "blue")}, "Authorization: Bearer s3cret\nX-Team: blue"},
		{"last value wins", []client.HTTPOption{client.WithHeader("X-Team", "red"), client.WithHeader("X-Team", "blue")}, "Authorization: \nX-Team: blue"},
		{"before the http client", []client.HTTPOption{client.WithHeader("X-Team", "blue"), client.WithHTTPClient(custom)}, "Authorization: \nX-Team: blue"},
		{"after the http client", []client.HTTPOption{client.WithHTTPClient(custom), client.WithHeader("X-Team", "blue")}, "Authorization: \nX-Team: blue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := callHeaders(t, client.HTTP(ts.URL, tc.opts...))

			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHeadersLeaveTheCallersHTTPClientAlone(t *testing.T) {
	t.Parallel()
	ts := headerEcho(t, "X-Team")
	custom := &http.Client{}

	callHeaders(t, client.HTTP(ts.URL, client.WithHTTPClient(custom), client.WithHeader("X-Team", "blue")))

	if custom.Transport != nil {
		t.Fatalf("the caller's client now has transport %T", custom.Transport)
	}
}

// staticHandler is an OAuth handler that holds a token already.
type staticHandler struct {
	mu          sync.Mutex
	authorizes  int
	tokenSource oauth2.TokenSource
}

func (h *staticHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	return h.tokenSource, nil
}

func (h *staticHandler) Authorize(context.Context, *http.Request, *http.Response) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.authorizes++
	return nil
}

var _ auth.OAuthHandler = (*staticHandler)(nil)

func TestOAuthHandlerSuppliesTheToken(t *testing.T) {
	t.Parallel()
	ts := headerEcho(t, "Authorization")
	handler := &staticHandler{tokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "from-oauth", TokenType: "Bearer"})}

	got := callHeaders(t, client.HTTP(ts.URL, client.WithOAuth(handler)))

	if got != "Authorization: Bearer from-oauth" {
		t.Fatalf("got %q", got)
	}
}

func TestWithTransportChangesTheSDKTransport(t *testing.T) {
	t.Parallel()
	ts := headerEcho(t, "X-Team")
	var seen string
	change := client.WithTransport(func(tr *mcp.StreamableClientTransport) { seen = tr.Endpoint })

	callHeaders(t, client.HTTP(ts.URL, change))

	if seen != ts.URL {
		t.Fatalf("saw %q", seen)
	}
}

func TestServerNeedingABearerTokenRejectsAClientWithoutOne(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("guarded")
	guarded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(guarded.Close)

	_, withoutErr := client.Connect(t.Context(), client.HTTP(guarded.URL))
	c, withErr := client.Connect(t.Context(), client.HTTP(guarded.URL, client.WithBearerToken("s3cret")))

	if withoutErr == nil || withErr != nil {
		t.Fatalf("without a token: %v; with: %v", withoutErr, withErr)
	}
	_ = c.Close()
}

func TestBearerTokenIsNotSentToAnotherOrigin(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization")+r.Header.Get("X-Team"))
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(elsewhere.Close)
	target := strings.Replace(elsewhere.URL, "127.0.0.1", "localhost", 1)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	followAll := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}

	_, err := client.Connect(t.Context(), client.HTTP(redirector.URL, client.WithHTTPClient(followAll),
		client.WithBearerToken("s3cret"), client.WithHeader("X-Team", "blue")))

	mu.Lock()
	defer mu.Unlock()
	if err == nil || len(seen) == 0 || slices.ContainsFunc(seen, func(s string) bool { return s != "" }) {
		t.Fatalf("err %v; the other origin saw %q", err, seen)
	}
}

func TestConnectRefusesAHeaderTheProtocolSets(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Mcp-Protocol-Version", "mcp-method", "Content-Type", "accept", "Last-Event-ID"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := client.Connect(t.Context(), client.HTTP("http://127.0.0.1:1/mcp", client.WithHeader(name, "nope")))

			if !errors.Is(err, client.ErrReservedHeader) || !strings.Contains(err.Error(), name) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAnEndpointThatIsNotAURLSendsNoHeaders(t *testing.T) {
	t.Parallel()

	_, err := client.Connect(t.Context(), client.HTTP("://not a url", client.WithBearerToken("s3cret")))

	if err == nil {
		t.Fatal("connected to something that is not a URL")
	}
}

// jsonServer serves headerEcho's tool with JSON responses instead of SSE
// streams, and answers a tools/call for "garbled" with a body that is not
// JSON-RPC.
func jsonServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "json", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "plain", InputSchema: object()}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "plain"}}}, nil
	})
	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Name") == "garbled" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("not json"))
			return
		}
		sdk.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestToolCallsReadJSONResponses(t *testing.T) {
	t.Parallel()
	ts := jsonServer(t)
	c, err := client.Connect(t.Context(), client.HTTP(ts.URL, client.WithHTTPClient(ts.Client())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	got, err := client.CallToolAs[string](t.Context(), c, "plain", nil)
	_, garbledErr := c.CallTool(t.Context(), "garbled", nil)

	if err != nil || got != "plain" || garbledErr == nil {
		t.Fatalf("got %q, %v; garbled %v", got, err, garbledErr)
	}
}

func TestAToolCallFailsWhenTheServerIsGone(t *testing.T) {
	t.Parallel()
	ts := jsonServer(t)
	c, err := client.Connect(t.Context(), client.HTTP(ts.URL, client.WithHTTPClient(ts.Client())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ts.CloseClientConnections()
	ts.Close()

	if _, err := c.CallTool(t.Context(), "plain", nil); err == nil {
		t.Fatal("called a tool on a server that is gone")
	}
}

func TestHTTPInvalidParamsPreservesTheServersRPCError(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(fastmcp.New("empty").Handler())
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	_, err = c.CallTool(t.Context(), "missing", nil)
	rpc, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpc.Code != jsonrpc.CodeInvalidParams || rpc.Message != `unknown tool "missing"` {
		t.Fatalf("got %v, RPC error %#v", err, rpc)
	}
}
