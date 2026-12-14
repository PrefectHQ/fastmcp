package openapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/openapi"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// petsDoc is a small API: one operation that reads a pet by id.
const petsDoc = `{
  "openapi": "3.0.3",
  "info": {"title": "pets", "version": "1"},
  "servers": [{"url": "{scheme}://{host}/v1", "variables": {"scheme": {"default": "http"}, "host": {"default": "pets.test"}}}],
  "paths": {
    "/pets/{id}": {
      "get": {
        "operationId": "get_pet",
        "summary": "Read a pet",
        "tags": ["pets"],
        "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "object", "properties": {"name": {"type": "string"}}}}}}}
      }
    }
  }
}`

// An api records the requests it gets and answers each with its handler.
type api struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
}

func newAPI(t *testing.T, handler http.HandlerFunc) *api {
	t.Helper()
	a := &api{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.requests = append(a.requests, r.Clone(context.Background()))
		a.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *api) sent() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*http.Request{}, a.requests...)
}

func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

// petsServer serves petsDoc against base, with opts.
func petsServer(t *testing.T, base string, opts ...openapi.Option) *fastmcp.Server {
	t.Helper()
	s, err := openapi.New("pets", []byte(petsDoc), append([]openapi.Option{openapi.WithBaseURL(base)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// callText calls a tool and returns its first text, and whether it is an
// error result.
func callText(t *testing.T, c *client.Client, name string, args any) (string, bool) {
	t.Helper()
	res, err := c.CallToolRaw(t.Context(), name, args)
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("tool content = %T, want text", res.Content[0])
	}
	return text.Text, res.IsError
}

func TestProviderWorksUnderTransforms(t *testing.T) {
	t.Parallel()
	a := newAPI(t, answer(`{"name":"Rex"}`))
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL(a.URL))
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("parent")
	s.AddProvider(p, fastmcp.WithNamespace("zoo"))
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"zoo_get_pet": {Name: "fetch_pet", Arguments: map[string]transform.Arg{"id": {Name: "pet"}}},
	}))
	c := fastmcptest.Connect(t, s)
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "fetch_pet" {
		t.Fatalf("tools = %v, want only fetch_pet", tools)
	}
	text, isError := callText(t, c, "fetch_pet", map[string]any{"pet": "7"})
	if isError || text != `{"name":"Rex"}` {
		t.Fatalf("result = %q (error %v)", text, isError)
	}
	if got := a.sent()[0].URL.Path; got != "/pets/7" {
		t.Errorf("path = %q, want /pets/7", got)
	}
}

func TestResourceTemplateWorksUnderANamespace(t *testing.T) {
	t.Parallel()
	a := newAPI(t, answer(`{"name":"Rex"}`))
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL(a.URL),
		openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("parent")
	s.AddProvider(p, fastmcp.WithNamespace("zoo"))
	c := fastmcptest.Connect(t, s)
	res, err := c.ReadResource(t.Context(), "resource://zoo/get_pet/7")
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Contents[0].Text; got != `{"name": "Rex"}` {
		t.Errorf("text = %q", got)
	}
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		doc  string
		opts []openapi.Option
		want string
	}{
		{"not JSON", `openapi: 3.0.0`, []openapi.Option{openapi.WithBaseURL("http://x")}, "openapi: "},
		{"no base URL", petsDoc, nil, "openapi: no base URL"},
		{"a relative base URL", petsDoc, []openapi.Option{openapi.WithBaseURL("/v1")}, `openapi: the base URL "/v1" is not an absolute http or https URL`},
		{"a file base URL", petsDoc, []openapi.Option{openapi.WithBaseURL("file:///etc")}, `openapi: the base URL "file:///etc" is not an absolute http or https URL`},
		{"an unparsable base URL", petsDoc, []openapi.Option{openapi.WithBaseURL("http://[::1")}, `is not an absolute http or https URL`},
		{"a document without servers", `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"paths":{}}`, []openapi.Option{openapi.WithServerURL()}, "openapi: no base URL"},
		{"an OpenAPI 3.2 document", strings.Replace(petsDoc, "3.0.3", "3.2.0", 1), []openapi.Option{openapi.WithServerURL()}, "only OpenAPI 3.0 and 3.1 are supported"},
		{"an invalid OpenAPI version", strings.Replace(petsDoc, "3.0.3", "3.any", 1), []openapi.Option{openapi.WithServerURL()}, "only OpenAPI 3.0 and 3.1 are supported"},
		{"a Swagger 2 document", `{"swagger":"2.0","info":{"title":"t","version":"1"},"paths":{}}`, []openapi.Option{openapi.WithBaseURL("http://x")}, "openapi: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := openapi.New("x", []byte(tc.doc), tc.opts...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestServerURLComesFromTheDocumentOnlyWhenAskedFor(t *testing.T) {
	t.Parallel()
	var got string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return jsonResponse(r, 200, `{}`), nil
	})
	s, err := openapi.New("pets", []byte(petsDoc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	c := fastmcptest.Connect(t, s)
	callText(t, c, "get_pet", map[string]any{"id": "1"})
	if got != "http://pets.test/v1/pets/1" {
		t.Errorf("url = %q", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

func TestRedirects(t *testing.T) {
	t.Parallel()
	other := newAPI(t, answer(`{"name":"elsewhere"}`))
	var self *api
	self = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pets/away":
			http.Redirect(w, r, other.URL+"/pets/x", http.StatusFound)
		case "/pets/home":
			http.Redirect(w, r, self.URL+"/pets/x", http.StatusFound)
		default:
			answer(`{"name":"home"}`)(w, r)
		}
	})
	cases := []struct {
		name string
		opts []openapi.Option
		id   string
		want string
	}{
		{"the default client follows none", nil, "home", "Error calling tool 'get_pet': HTTP error 302: Found - Location: " + self.URL + "/pets/x"},
		{"a client's policy follows one to the same origin", []openapi.Option{openapi.WithHTTPClient(&http.Client{})}, "home", `{"name":"home"}`},
		{"no client follows one to another origin", []openapi.Option{openapi.WithHTTPClient(&http.Client{})}, "away", "Error calling tool 'get_pet': HTTP error 302: Found - Location: " + other.URL + "/pets/x"},
		{"a client's own policy applies", []openapi.Option{openapi.WithHTTPClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}})}, "home", "Error calling tool 'get_pet': HTTP error 302: Found - Location: " + self.URL + "/pets/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, petsServer(t, self.URL, tc.opts...))
			if text, _ := callText(t, c, "get_pet", map[string]any{"id": tc.id}); text != tc.want {
				t.Errorf("text = %q, want %q", text, tc.want)
			}
		})
	}
	t.Cleanup(func() {
		if n := len(other.sent()); n != 0 {
			t.Errorf("the other origin got %d requests", n)
		}
	})
}

func TestTenRedirectsAreTheDefaultLimit(t *testing.T) {
	t.Parallel()
	var self *api
	self = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, self.URL+"/pets/again", http.StatusFound)
	})
	c := fastmcptest.Connect(t, petsServer(t, self.URL, openapi.WithHTTPClient(&http.Client{})))
	text, isError := callText(t, c, "get_pet", map[string]any{"id": "1"})
	if !isError || text != "Error calling tool 'get_pet': the request to the API failed" {
		t.Errorf("text = %q (error %v)", text, isError)
	}
	if n := len(self.sent()); n != 10 {
		t.Errorf("requests = %d, want 10", n)
	}
}

func TestFailedCalls(t *testing.T) {
	t.Parallel()
	refused := errors.New("dial tcp 10.0.0.7:443: connection refused")
	cases := []struct {
		name string
		rt   roundTripFunc
		opts []openapi.Option
		want string
	}{
		{
			"a transport error hides its cause", func(*http.Request) (*http.Response, error) { return nil, refused }, nil,
			"Error calling tool 'get_pet': the request to the API failed",
		},
		{"a timeout", func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}, []openapi.Option{openapi.WithTimeout(time.Nanosecond)}, "Upstream request timed out, please retry"},
		{"a response over the size bound", func(r *http.Request) (*http.Response, error) {
			return jsonResponse(r, 200, `{"name":"`+strings.Repeat("x", 64)+`"}`), nil
		}, []openapi.Option{openapi.WithMaxResponseSize(32)}, "Error calling tool 'get_pet': the API's response is larger than 32 bytes"},
		{"a body that fails to read", func(r *http.Request) (*http.Response, error) {
			res := jsonResponse(r, 200, "")
			res.Body = io.NopCloser(failingReader{})
			return res, nil
		}, nil, "Error calling tool 'get_pet': the request to the API failed"},
		{"a body that times out", func(r *http.Request) (*http.Response, error) {
			res := jsonResponse(r, 200, "")
			res.Body = io.NopCloser(timeoutReader{})
			return res, nil
		}, nil, "Upstream request timed out, please retry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := append([]openapi.Option{openapi.WithHTTPClient(&http.Client{Transport: tc.rt})}, tc.opts...)
			c := fastmcptest.Connect(t, petsServer(t, "http://pets.test", opts...))
			text, isError := callText(t, c, "get_pet", map[string]any{"id": "1"})
			if !isError || text != tc.want {
				t.Errorf("text = %q (error %v), want %q", text, isError, tc.want)
			}
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

type timeoutReader struct{}

func (timeoutReader) Read([]byte) (int, error) { return 0, timeoutError{} }

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return false }

func TestMaskedErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		want   string
	}{
		{"an HTTP error", 404, "Error calling tool 'get_pet'"},
		{"a rate limit", 429, "Rate limited by upstream API, please retry later"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) { return jsonResponse(r, tc.status, `{"secret":1}`), nil })
			s := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: rt}),
				openapi.WithServerOptions(fastmcp.WithMaskErrorDetails()))
			c := fastmcptest.Connect(t, s)
			if text, _ := callText(t, c, "get_pet", map[string]any{"id": "1"}); text != tc.want {
				t.Errorf("text = %q, want %q", text, tc.want)
			}
		})
	}
}

func TestMaskedReadError(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) { return jsonResponse(r, 500, `{"secret":1}`), nil })
	s := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: rt}),
		openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}),
		openapi.WithServerOptions(fastmcp.WithMaskErrorDetails()))
	c := fastmcptest.Connect(t, s)
	_, err := c.ReadResource(t.Context(), "resource://get_pet/1")
	if err == nil || !strings.HasSuffix(err.Error(), "Error reading resource 'resource://get_pet/1'") {
		t.Errorf("err = %v", err)
	}
}

func TestACallerThatGoesAwayGetsItsContextError(t *testing.T) {
	t.Parallel()
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL("http://pets.test"),
		openapi.WithRouteMaps(openapi.RouteMap{Methods: []string{"POST"}, Type: openapi.ResourceTemplate}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, handled, err := p.CallTool(ctx, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_pet", Arguments: json.RawMessage(`{"id":"1"}`)}})
	if !handled || !errors.Is(err, context.Canceled) {
		t.Errorf("handled %v, err %v", handled, err)
	}
	tp, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL("http://pets.test"),
		openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	if err != nil {
		t.Fatal(err)
	}
	_, handled, err = tp.ReadResource(ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "resource://get_pet/1"}})
	if !handled || !errors.Is(err, context.Canceled) {
		t.Errorf("handled %v, err %v", handled, err)
	}
}

func TestCallToolDirectly(t *testing.T) {
	t.Parallel()
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL("http://pets.test"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		tool    string
		args    string
		handled bool
		want    string
	}{
		{"a tool it does not have", "nope", `{}`, false, ""},
		{"arguments that are not an object", "get_pet", `[1]`, true, "invalid arguments: arguments must be an object"},
		{"arguments that are not JSON", "get_pet", `{`, true, "invalid arguments: "},
		{"no arguments", "get_pet", ``, true, "Missing required arguments: id"},
		{"null arguments", "get_pet", `null`, true, "Missing required arguments: id"},
		{"a null path argument", "get_pet", `{"id":null}`, true, "Missing required arguments: id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, handled, err := p.CallTool(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: tc.tool, Arguments: json.RawMessage(tc.args)}})
			if handled != tc.handled {
				t.Fatalf("handled = %v", handled)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.want)) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReadsOfOtherURIsAreNotHandled(t *testing.T) {
	t.Parallel()
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL("http://pets.test"),
		openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	if err != nil {
		t.Fatal(err)
	}
	for _, uri := range []string{"resource://other", "resource://get_pet", "resource://get_pet/", "resource://get_pet/1/2", "resource://get_petx/1"} {
		_, handled, err := p.ReadResource(t.Context(), &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: uri}})
		if handled || err != nil {
			t.Errorf("%s: handled %v, err %v", uri, handled, err)
		}
	}
}

func TestToolsForbidTasks(t *testing.T) {
	t.Parallel()
	p, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL("http://pets.test"))
	if err != nil {
		t.Fatal(err)
	}
	f, ok := p.(interface {
		ForbidsTasks(context.Context, string) bool
	})
	if !ok || !f.ForbidsTasks(t.Context(), "get_pet") {
		t.Error("the provider does not forbid tasks")
	}
}

// headerEcho answers with the request's headers.
func headerEcho(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(r.Header)
}

// connectHTTP connects a client that sends headers to s over HTTP, so
// that the server sees the request's headers.
func connectHTTP(t *testing.T, s *fastmcp.Server, headers http.Header) *client.Client {
	t.Helper()
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	var opts []client.HTTPOption
	for name, values := range headers {
		opts = append(opts, client.WithHeader(name, values[0]))
	}
	c, err := client.Connect(t.Context(), client.HTTP(hs.URL, opts...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestForwardedHeaders(t *testing.T) {
	t.Parallel()
	sent := http.Header{
		"Authorization":   {"Bearer secret"},
		"Cookie":          {"sid=1"},
		"X-Tenant":        {"acme"},
		"X-Request-Id":    {"r1"},
		"Accept-Language": {"fr"},
	}
	cases := []struct {
		name string
		opts []openapi.Option
		want []string
		not  []string
	}{
		{"by default, all but credentials and MCP headers", nil, []string{"X-Tenant", "X-Request-Id", "Accept-Language"}, []string{"Authorization", "Cookie", "Mcp-Session-Id", "Mcp-Protocol-Version"}},
		{"only the named ones", []openapi.Option{openapi.WithForwardedHeaders("x-tenant", "Authorization")}, []string{"X-Tenant"}, []string{"X-Request-Id", "Authorization"}},
		{"none", []openapi.Option{openapi.WithForwardedHeaders("X-Tenant"), openapi.WithoutForwardedHeaders()}, nil, []string{"X-Tenant", "X-Request-Id", "Accept-Language"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, headerEcho)
			s := petsServer(t, a.URL, tc.opts...)
			c := connectHTTP(t, s, sent)
			callText(t, c, "get_pet", map[string]any{"id": "1"})
			got := a.sent()[0].Header
			for _, h := range tc.want {
				if got.Get(h) != sent.Get(h) {
					t.Errorf("%s = %q, want %q", h, got.Get(h), sent.Get(h))
				}
			}
			for _, h := range tc.not {
				if got.Get(h) != "" {
					t.Errorf("%s was forwarded: %q", h, got.Get(h))
				}
			}
		})
	}
}

func TestAForwardedHeaderDoesNotReplaceAParameter(t *testing.T) {
	t.Parallel()
	doc := strings.Replace(petsDoc, `"parameters": [`, `"parameters": [{"name": "X-Tenant", "in": "header", "schema": {"type": "string"}}, `, 1)
	a := newAPI(t, headerEcho)
	s, err := openapi.New("pets", []byte(doc), openapi.WithBaseURL(a.URL))
	if err != nil {
		t.Fatal(err)
	}
	c := connectHTTP(t, s, http.Header{"X-Tenant": {"from-client"}})
	callText(t, c, "get_pet", map[string]any{"id": "1", "X-Tenant": "from-argument"})
	if got := a.sent()[0].Header.Values("X-Tenant"); len(got) != 1 || got[0] != "from-argument" {
		t.Errorf("X-Tenant = %q", got)
	}
}

func TestComponentOptions(t *testing.T) {
	t.Parallel()
	var seen []string
	s, err := openapi.New("pets", []byte(petsDoc), openapi.WithBaseURL("http://pets.test"),
		openapi.WithNames(map[string]string{"get_pet": "Fetch a pet!"}),
		openapi.WithRouteMapFunc(func(r openapi.Route, kind openapi.ComponentType) openapi.ComponentType {
			seen = append(seen, r.Method+" "+r.Path)
			return kind
		}),
		openapi.WithComponentFunc(func(r openapi.Route, c *openapi.Component) {
			c.Title = "Pet reader"
			c.Meta = map[string]any{"owner": r.Tags[0], "fastmcp": map[string]any{"extra": true}}
			c.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
		}),
		openapi.WithoutOutputValidation(),
		openapi.WithTags("b", "a", "b"),
	)
	if err != nil {
		t.Fatal(err)
	}
	c := fastmcptest.Connect(t, s)
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(tools[0])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"_meta":{"fastmcp":{"extra":true,"tags":["a","b","pets"]},"owner":"pets"},` +
		`"annotations":{"idempotentHint":false,"readOnlyHint":true},"description":"Read a pet",` +
		`"inputSchema":{"properties":{"id":{"type":"string"}},"required":["id"],"type":"object"},` +
		`"name":"Fetch_a_pet","outputSchema":{"additionalProperties":true,"type":"object"},"title":"Pet reader"}`
	if string(got) != want {
		t.Errorf("tool =\n%s\nwant\n%s", got, want)
	}
	if len(seen) != 1 || seen[0] != "GET /pets/{id}" {
		t.Errorf("route map function saw %v", seen)
	}
}

func TestRouteMaps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		m    openapi.RouteMap
		want string
	}{
		{"a method that matches", openapi.RouteMap{Methods: []string{"GET"}, Type: openapi.Exclude}, "excluded"},
		{"a method that does not", openapi.RouteMap{Methods: []string{"POST"}, Type: openapi.Exclude}, "tool"},
		{"a pattern that matches", openapi.RouteMap{Pattern: regexp.MustCompile(`^/pets/`), Type: openapi.Resource}, "resource"},
		{"a pattern that does not", openapi.RouteMap{Pattern: regexp.MustCompile(`^/users`), Type: openapi.Resource}, "tool"},
		{"tags that match", openapi.RouteMap{Tags: []string{"pets"}, Type: openapi.ResourceTemplate}, "template"},
		{"tags that do not", openapi.RouteMap{Tags: []string{"pets", "admin"}, Type: openapi.ResourceTemplate}, "tool"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, petsServer(t, "http://pets.test", openapi.WithRouteMaps(tc.m)))
			if got := kindListed(t, c); got != tc.want {
				t.Errorf("listed a %s, want a %s", got, tc.want)
			}
		})
	}
}

// kindListed returns which kind of component a client lists.
func kindListed(t *testing.T, c *client.Client) string {
	t.Helper()
	tools, _ := c.ListTools(t.Context())
	resources, _ := c.ListResources(t.Context())
	templates, _ := c.ListResourceTemplates(t.Context())
	switch {
	case len(tools) > 0:
		return "tool"
	case len(resources) > 0:
		return "resource"
	case len(templates) > 0:
		return "template"
	}
	return "excluded"
}

func TestComponentMetadataTagsControlVisibility(t *testing.T) {
	t.Parallel()
	s, err := openapi.New("pets", []byte(petsDoc), openapi.WithServerURL(),
		openapi.WithComponentFunc(func(_ openapi.Route, c *openapi.Component) {
			c.Tags = nil
			c.Meta = mcp.Meta{"fastmcp": mcp.Meta{"owner": "ops", "tags": []any{"admin"}}}
		}))
	if err != nil {
		t.Fatal(err)
	}
	client := fastmcptest.Connect(t, s)
	tools, err := client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(tools[0].Meta)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"fastmcp":{"owner":"ops","tags":["admin"]}}` {
		t.Errorf("got metadata %s", got)
	}
	s.Disable(fastmcp.Match{Tags: []string{"admin"}})
	tools, err = client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 0 {
		t.Errorf("listed %v", tools)
	}
}
