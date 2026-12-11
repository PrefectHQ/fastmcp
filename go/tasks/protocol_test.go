package tasks_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// finishedSum creates a task of "sum" on s and waits for it to end.
func finishedSum(t *testing.T, c *client.Client) string {
	t.Helper()
	task, err := c.CallToolTask(t.Context(), "sum", pair{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	return task.ID()
}

func code(err error) int64 {
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		return 0
	}
	return rpcErr.Code
}

func TestTaskMethodsRefuseAClientWithoutTheExtension(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum)
	id := finishedSum(t, fastmcptest.Connect(t, s))
	cs := rawClient(t, s, false)

	calls := map[string]error{}
	_, calls["tasks/get"] = getTask(t.Context(), cs, id)
	calls["tasks/update"] = update(t.Context(), cs, id, map[string]any{})
	_, calls["tasks/cancel"] = mcp.CallCustomMethod[*taskParams, *ackResult](t.Context(), cs, "tasks/cancel", &taskParams{TaskID: id})

	for method, err := range calls {
		if code(err) != -32021 {
			t.Errorf("%s: got %v", method, err)
		}
	}
}

func TestAnUnknownTaskIsNotFound(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, serve(t, tasks.New(), addSum), true)

	_, err := getTask(t.Context(), cs, "nope")

	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "Task nope not found" {
		t.Fatalf("got %v", err)
	}
}

func TestTaskMethodsAcknowledgeWithResultTypeComplete(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum)
	id := finishedSum(t, fastmcptest.Connect(t, s))
	cs := rawClient(t, s, true)

	got, err := getTask(t.Context(), cs, id)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := mcp.CallCustomMethod[*taskParams, *ackResult](t.Context(), cs, "tasks/cancel", &taskParams{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := mcp.CallCustomMethod[*updateParams, *ackResult](t.Context(), cs, "tasks/update", &updateParams{TaskID: id, InputResponses: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}

	if got.ResultType != "complete" || cancelled.ResultType != "complete" || updated.ResultType != "complete" {
		t.Fatalf("got %q, %q, %q", got.ResultType, cancelled.ResultType, updated.ResultType)
	}
}

// headerTransport sets a header on every request.
type headerTransport struct {
	name, value string
}

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(h.name, h.value)
	return http.DefaultTransport.RoundTrip(req)
}

// httpRawClient connects a go-sdk client that declares the tasks
// extension to url, and sends the header name: value with every request.
func httpRawClient(t *testing.T, url, name, value string) *mcp.ClientSession {
	t.Helper()
	caps := &mcp.ClientCapabilities{}
	caps.AddExtension(tasks.ExtensionID, nil)
	c := mcp.NewClient(&mcp.Implementation{Name: "raw", Version: "0"}, &mcp.ClientOptions{Capabilities: caps})
	addWireMethods(c)
	transport := &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: headerTransport{name, value}}}
	cs, err := c.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// A mismatch is answered with HTTP status 400, which the SDK client
// reports as "Bad Request".
func TestTheMcpNameHeaderMustNameTheTask(t *testing.T) {
	t.Parallel()
	s := serve(t, tasks.New(tasks.Tool("sum", tasks.Optional)), addSum)
	id := finishedSum(t, fastmcptest.Connect(t, s))
	srv := httptestServer(t, s)
	cases := map[string]struct {
		header string
		code   int64
	}{
		"plain":         {id, 0},
		"base64":        {"=?base64?" + base64.StdEncoding.EncodeToString([]byte(id)) + "?=", 0},
		"another task":  {"another", mcp.CodeHeaderMismatch},
		"broken base64": {"=?base64?!!?=", mcp.CodeHeaderMismatch},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := httpRawClient(t, srv.URL, "Mcp-Name", tc.header)

			_, err := getTask(t.Context(), cs, id)

			if code(err) != tc.code || tc.code != 0 && !strings.Contains(err.Error(), "Bad Request") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// tokens are the bearer tokens of two users of one OAuth client, and of
// a client with no user.
func tokens() *auth.StaticTokenVerifier {
	return &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"ada":   {ClientID: "app", Subject: "ada"},
		"grace": {ClientID: "app", Subject: "grace"},
		"app":   {ClientID: "app:1/x"},
	}}
}

func TestOnlyTheCallerWhoCreatedATaskFindsIt(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("scoped", fastmcp.WithAuth(tokens()), fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithExtension(tasks.New(tasks.Tool("sum", tasks.Optional))))
	addSum(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	srv := httptestServer(t, s)
	ada, err := client.Connect(t.Context(), client.HTTP(srv.URL, client.WithBearerToken("ada")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ada.Close() })
	id := finishedSum(t, ada)

	errs := map[string]error{}
	for _, token := range []string{"ada", "grace", "app"} {
		_, errs[token] = getTask(t.Context(), httpRawClient(t, srv.URL, "Authorization", "Bearer "+token), id)
	}

	if errs["ada"] != nil || code(errs["grace"]) != jsonrpc.CodeInvalidParams || code(errs["app"]) != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", errs)
	}
}
