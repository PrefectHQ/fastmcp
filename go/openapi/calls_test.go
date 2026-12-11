package openapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

// A callCase is one entry of testdata/calls/cases.json: a tool call or a
// resource read, and the response the API gives it.
type callCase struct {
	Name      string          `json:"name"`
	Config    string          `json:"config"`
	Tool      string          `json:"tool"`
	URI       string          `json:"uri"`
	Arguments json.RawMessage `json:"arguments"`
	Response  struct {
		Status   int    `json:"status"`
		Type     string `json:"type"`
		Body     string `json:"body"`
		Location string `json:"location"`
	} `json:"response"`
}

// body returns the response body; "LONG" stands for a long one, as in
// testdata/golden.py.
func (c callCase) body() string {
	if c.Response.Body == "LONG" {
		return strings.Repeat("é", 1200)
	}
	return c.Response.Body
}

// recordedRequest is a request as testdata/golden.py records it.
type recordedRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// A recordingTransport answers every request with its case's response,
// and records the request, standing in for the API.
type recordingTransport struct {
	c    callCase
	sent []recordedRequest
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	rt.sent = append(rt.sent, record(req, body))
	header := http.Header{}
	if rt.c.Response.Type != "" {
		header.Set("Content-Type", rt.c.Response.Type)
	}
	if rt.c.Response.Location != "" {
		header.Set("Location", rt.c.Response.Location)
	}
	return &http.Response{
		StatusCode: rt.c.Response.Status,
		Status:     strconv.Itoa(rt.c.Response.Status) + " " + http.StatusText(rt.c.Response.Status),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(rt.c.body())),
		Request:    req,
	}, nil
}

// record keeps what testdata/golden.py keeps of a request: the Cookie,
// Content-Type, and X- headers, and the body as Latin-1, with a multipart
// boundary replaced.
func record(req *http.Request, body []byte) recordedRequest {
	headers := map[string]string{}
	for name, values := range req.Header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-") || lower == "cookie" || lower == "content-type" {
			headers[lower] = strings.Join(values, ", ")
		}
	}
	runes := make([]rune, len(body))
	for i, b := range body {
		runes[i] = rune(b)
	}
	text := string(runes)
	if _, params, err := mime.ParseMediaType(headers["content-type"]); err == nil && params["boundary"] != "" {
		text = strings.ReplaceAll(text, params["boundary"], "BOUNDARY")
		headers["content-type"] = strings.ReplaceAll(headers["content-type"], params["boundary"], "BOUNDARY")
	}
	return recordedRequest{Method: req.Method, URL: req.URL.String(), Headers: headers, Body: text}
}

// callOptions are the options of a case's configuration.
var callOptions = map[string][]openapi.Option{
	"":           nil,
	"components": goldenConfigs["components"],
}

// run makes the case's call against store.json and returns the requests
// the provider sent and the result, as JSON values.
func (c callCase) run(t *testing.T, doc []byte) ([]recordedRequest, any) {
	t.Helper()
	rt := &recordingTransport{c: c}
	opts := append([]openapi.Option{
		openapi.WithBaseURL("http://api.test/v1"),
		openapi.WithHTTPClient(&http.Client{Transport: rt}),
	}, callOptions[c.Config]...)
	s, err := openapi.New("calls", doc, opts...)
	if err != nil {
		t.Fatal(err)
	}
	cl := fastmcptest.Connect(t, s)
	var result any
	if c.URI != "" {
		result, err = cl.ReadResource(t.Context(), c.URI)
	} else {
		result, err = cl.CallToolRaw(t.Context(), c.Tool, c.Arguments)
	}
	if err != nil {
		return rt.sent, map[string]any{"error": err.Error()}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return rt.sent, out
}

// pythonPrefixes are what Python FastMCP adds to an error's message that
// fastmcp-go does not: the call it failed, when errors are not masked, and
// the Python exception's type; and what the Go client adds to a JSON-RPC
// error: the method.
var pythonPrefixes = regexp.MustCompile(`Error (calling tool|reading resource) '[^']*': |ValueError: |calling "[^"]*": `)

// normalizedResult removes what differs between the two implementations
// for reasons outside this package: the newer protocol fields that Python
// FastMCP sends, a false isError, and the error prefixes above.
func normalizedResult(v any) any {
	fields, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for _, k := range []string{"resultType", "cacheScope", "ttlMs"} {
		delete(fields, k)
	}
	if meta, ok := fields["_meta"].(map[string]any); ok {
		delete(meta, "io.modelcontextprotocol/serverInfo")
		if len(meta) == 0 {
			delete(fields, "_meta")
		}
	}
	if fields["isError"] == false {
		delete(fields, "isError")
	}
	if msg, ok := fields["error"].(string); ok {
		msg = pythonPrefixes.ReplaceAllString(msg, "")
		// encoding/json adds context to this syntax error in newer Go versions.
		if strings.HasPrefix(msg, "the API's response is not valid JSON: ") {
			msg = strings.TrimSuffix(msg, " looking for beginning of value")
		}
		fields["error"] = msg
	}
	if content, ok := fields["content"].([]any); ok {
		for _, item := range content {
			if c, ok := item.(map[string]any); ok {
				if text, ok := c["text"].(string); ok {
					c["text"] = pythonPrefixes.ReplaceAllString(text, "")
				}
			}
		}
	}
	return fields
}

// goldenCall is a case's entry in testdata/golden/calls.json.
type goldenCall struct {
	Requests []recordedRequest `json:"requests"`
	Result   any               `json:"result"`
}

// refused is the result of a call the server refuses before it reaches
// the provider.
func refused(msg string) goldenCall {
	return goldenCall{Requests: []recordedRequest{}, Result: map[string]any{
		"isError": true,
		"content": []any{map[string]any{"type": "text", "text": msg}},
	}}
}

// callDepartures are the cases where fastmcp-go deliberately answers
// otherwise than Python FastMCP, with what it answers.
var callDepartures = map[string]goldenCall{
	// Python's server refuses the text result of a tool with an output
	// schema; fastmcp-go returns the text, as the API sent it.
	"text response": {
		Requests: []recordedRequest{{Method: "DELETE", URL: "http://api.test/v1/items/1", Headers: map[string]string{}}},
		Result:   map[string]any{"content": []any{map[string]any{"type": "text", "text": "deleted"}}},
	},
	// A fastmcp-go server checks a provider's arguments against the input
	// schema it lists, which does not accept null for these; Python sends
	// the request without them.
	"null optional is dropped": refused(`invalid arguments: "q" must be a string, not null`),
	"null whole body":          refused(`invalid arguments: "v" must be an integer, not null`),
	// httpx's mock transport takes a header with a line break, which a
	// real transport refuses; fastmcp-go refuses it before sending.
	"header line break": refused("Error building request for GET /flags/{flag}/{when}: Header parameter 'X-Line' contains a line break"),
	// Python names its codec in the message.
	"latin-1 body outside latin-1": refused(`Error building request for PUT /latin: the body has '☃', which iso-8859-1 cannot encode`),
	// Python writes a list in a multipart field as its repr; fastmcp-go
	// writes it as JSON.
	"multipart non-default encoding": {
		Requests: []recordedRequest{{
			Method: "POST", URL: "http://api.test/v1/parts",
			Headers: map[string]string{"content-type": "multipart/form-data; boundary=BOUNDARY"},
			Body: "--BOUNDARY\r\nContent-Disposition: form-data; name=\"ids\"\r\n\r\n[\"a\",\"b\"]\r\n" +
				"--BOUNDARY\r\nContent-Disposition: form-data; name=\"same\"\r\n\r\nc\r\n" +
				"--BOUNDARY\r\nContent-Disposition: form-data; name=\"same\"\r\n\r\nd\r\n" +
				"--BOUNDARY\r\nContent-Disposition: form-data; name=\"flag\"\r\n\r\ntrue\r\n--BOUNDARY--\r\n",
		}},
		Result: map[string]any{"content": []any{map[string]any{"type": "text", "text": "{}"}}, "structuredContent": map[string]any{}},
	},
	// Python rewrites the API's numbers in a tool's text as pydantic writes
	// them; fastmcp-go repeats them as the API wrote them.
	"json strings": {
		Requests: []recordedRequest{{Method: "GET", URL: "http://api.test/v1/loose", Headers: map[string]string{}}},
		Result: map[string]any{
			"content":           []any{map[string]any{"type": "text", "text": `{"q":"\"\\\n\r\t\b\f\u0001 é 😀","t":true,"f":false,"z":null,"n":-1.0e-7}`}},
			"structuredContent": map[string]any{"q": "\"\\\n\r\t\b\f\u0001 é 😀", "t": true, "f": false, "z": nil, "n": -1e-7},
		},
	},
	// The messages of a read that fails differ: the root package's for a
	// URI no resource matches, and Go's JSON decoder's for a body that is
	// not JSON.
	"read unknown template": {Requests: []recordedRequest{}, Result: map[string]any{"error": "Resource not found"}},
	"read invalid json resource": {
		Requests: []recordedRequest{{Method: "GET", URL: "http://api.test/v1/loose", Headers: map[string]string{}}},
		Result:   map[string]any{"error": "the API's response is not valid JSON: invalid character 'o'"},
	},
}

// TestCallsMatchPython makes each call of testdata/calls/cases.json and
// compares the request the provider sends and the result it returns with
// what Python FastMCP 4.2.8 sends and returns, which testdata/golden.py
// recorded.
func TestCallsMatchPython(t *testing.T) {
	t.Parallel()
	doc := readFile(t, "testdata/calls/store.json")
	var cases []callCase
	if err := json.Unmarshal(readFile(t, "testdata/calls/cases.json"), &cases); err != nil {
		t.Fatal(err)
	}
	var golden map[string]goldenCall
	if err := json.Unmarshal(readFile(t, "testdata/golden/calls.json"), &golden); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			want := golden[c.Name]
			want.Result = normalizedResult(want.Result)
			if departure, ok := callDepartures[c.Name]; ok {
				want = departure
			}
			if c.Name == "body accepts extra properties" {
				// PrefectHQ/fastmcp#7216 forwards extra arguments allowed by
				// the JSON body schema. FastMCP 4.2.8 predates that change.
				want.Requests[0].Body = `{"id":"b","extra":"e","other":"o"}`
			}
			sent, result := c.run(t, doc)
			if want.Requests == nil {
				want.Requests = []recordedRequest{}
			}
			if sent == nil {
				sent = []recordedRequest{}
			}
			if !reflect.DeepEqual(sent, want.Requests) {
				t.Errorf("Go sends\n%s\nPython sends\n%s", indent(sent), indent(want.Requests))
			}
			if got := normalizedResult(result); !reflect.DeepEqual(got, want.Result) {
				t.Errorf("Go returns\n%s\nPython returns\n%s", indent(got), indent(want.Result))
			}
		})
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS("."), path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func indent(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	_ = enc.Encode(v)
	return buf.String()
}
