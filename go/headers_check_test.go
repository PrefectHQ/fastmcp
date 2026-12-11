package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type namedParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// regionSchema marks the region argument with x-mcp-header: Region.
var regionSchema = &jsonschema.Schema{
	Type: "object",
	Properties: map[string]*jsonschema.Schema{
		"region": {Type: "string", Extra: map[string]any{"x-mcp-header": "Region"}},
	},
}

// namedServer returns a server whose example/named method checks its
// request's headers against its name and arguments.
func namedServer() *fastmcp.Server {
	named := fastmcp.CustomMethod("example/named", func(ctx context.Context, p *namedParams) (*echoResult, error) {
		if err := fastmcp.CheckRequestHeaders(ctx, p.Name, regionSchema, p.Arguments); err != nil {
			return nil, err
		}
		return &echoResult{Text: "ok"}, nil
	})
	return fastmcp.New("named", withTestStateKey(), quiet(), fastmcp.WithExtension(recordingExtension{id: "com.example/named", methods: []fastmcp.Method{named}, journal: &journal{}}))
}

// postNamed posts example/named for deploy in us-west1 with header and
// returns the response's status and body.
func postNamed(t *testing.T, url string, header http.Header) (int, string) {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"example/named","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"deploy","arguments":{"region":"us-west1"}}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "example/named")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := ownClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got)
}

func TestCheckRequestHeadersRefusesMismatchedHeadersOverHTTP(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(namedServer().Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct {
		header   http.Header
		status   int
		mismatch bool
	}{
		"matching":        {http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"us-west1"}}, http.StatusOK, false},
		"base64 name":     {http.Header{"Mcp-Name": {"=?base64?ZGVwbG95?="}, "Mcp-Param-Region": {"us-west1"}}, http.StatusOK, false},
		"no name":         {http.Header{"Mcp-Param-Region": {"us-west1"}}, http.StatusBadRequest, true},
		"other name":      {http.Header{"Mcp-Name": {"destroy"}, "Mcp-Param-Region": {"us-west1"}}, http.StatusBadRequest, true},
		"repeated name":   {http.Header{"Mcp-Name": {"deploy", "deploy"}, "Mcp-Param-Region": {"us-west1"}}, http.StatusBadRequest, true},
		"no param":        {http.Header{"Mcp-Name": {"deploy"}}, http.StatusBadRequest, true},
		"other param":     {http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}}, http.StatusBadRequest, true},
		"undecodable":     {http.Header{"Mcp-Name": {"=?base64?!!?="}, "Mcp-Param-Region": {"us-west1"}}, http.StatusBadRequest, true},
		"wrong-case name": {http.Header{"Mcp-Name": {"Deploy"}, "Mcp-Param-Region": {"us-west1"}}, http.StatusBadRequest, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status, body := postNamed(t, web.URL, c.header)

			if status != c.status || strings.Contains(body, `"code":-32020`) != c.mismatch {
				t.Fatalf("status %d, body %s; want status %d and mismatch %v", status, body, c.status, c.mismatch)
			}
		})
	}
}

func TestCheckRequestHeadersChecksNothingOffHTTP(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, s *fastmcp.Server) mcp.Transport{
		"memory": func(_ *testing.T, s *fastmcp.Server) mcp.Transport { return s.InMemory() },
		"stdio": func(t *testing.T, s *fastmcp.Server) mcp.Transport {
			t.Helper()
			r, w, target := stdioPipes()
			done := runInBackground(t.Context(), s, fastmcp.WithIO(r, w))
			t.Cleanup(func() {
				_ = target.Writer.Close()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			return target
		},
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := namedServer()
			c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
			if err := mcp.AddSendingCustomMethod[*namedParams, *echoResult](c, "example/named"); err != nil {
				t.Fatal(err)
			}
			cs, err := c.Connect(t.Context(), target(t, s), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cs.Close() })

			_, err = mcp.CallCustomMethod[*namedParams, *echoResult](t.Context(), cs, "example/named",
				&namedParams{Name: "deploy", Arguments: json.RawMessage(`{"region":"us-west1"}`)})
			if err != nil {
				t.Fatalf("the call failed: %v", err)
			}
		})
	}
}

func TestCheckRequestHeadersReturnsAHeaderMismatchError(t *testing.T) {
	t.Parallel()
	got := make(chan error, 1)
	named := fastmcp.CustomMethod("example/named", func(ctx context.Context, p *namedParams) (*echoResult, error) {
		got <- fastmcp.CheckRequestHeaders(ctx, p.Name, nil, p.Arguments)
		return &echoResult{}, nil
	})
	s := fastmcp.New("named", withTestStateKey(), quiet(), fastmcp.WithExtension(recordingExtension{id: "com.example/named", methods: []fastmcp.Method{named}, journal: &journal{}}))
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)

	postNamed(t, web.URL, http.Header{"Mcp-Name": {"destroy"}})

	var rpcErr *jsonrpc.Error
	if err := <-got; !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeHeaderMismatch {
		t.Fatalf("CheckRequestHeaders = %v, want a -32020 error", err)
	}
}
