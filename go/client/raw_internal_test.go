package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sink is a connection that drops what is written to it.
type sink struct{ mcp.Connection }

func (sink) Write(context.Context, jsonrpc.Message) error { return nil }

func TestTheTapForgetsACallWhoseContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tap := &tapConn{Connection: sink{}, calls: map[string]tappedCall{}}
		ctx, cancel := context.WithCancel(t.Context())
		id, _ := jsonrpc.MakeID(int64(1))

		if err := tap.Write(withRawCall(ctx, &rawCall{}), &jsonrpc.Request{ID: id, Method: "tools/call"}); err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()

		if len(tap.calls) != 0 {
			t.Fatalf("the tap still holds %d calls", len(tap.calls))
		}
	})
}

func TestARequestSentAgainRestartsItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		expired := false
		call := &rawCall{round: time.Second, expire: func() { expired = true }}

		call.sent()
		call.sent()
		call.answered(nil)
		time.Sleep(2 * time.Second)

		if expired {
			t.Fatal("the first bound expired after the answer")
		}
	})
}

func TestTheSSETapReadsWhatGoSDKReads(t *testing.T) {
	t.Parallel()
	const result = `{"jsonrpc":"2.0","id":1,"result":{"resultType":"task"}}`
	cases := []struct {
		name, body, want string
	}{
		{"an event", "data: " + result + "\n\n", `{"resultType":"task"}`},
		{"a message event", "event: message\ndata: " + result + "\n\n", `{"resultType":"task"}`},
		{"an event of another name", "event: other\ndata: " + result + "\n\n", ""},
		{"an event the body ends", "data: " + result + "\n", `{"resultType":"task"}`},
		{"an event the body ends mid-line", "data: " + result, `{"resultType":"task"}`},
		{"a comment", ": data: " + result + "\n\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			call := &rawCall{}
			r := &sseReader{body: io.NopCloser(strings.NewReader(tc.body)), call: call}

			if _, err := io.ReadAll(r); err != nil {
				t.Fatal(err)
			}

			if got := string(call.lastResult()); got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// capture is a round tripper that keeps the request it gets.
type capture struct{ req *http.Request }

func (c *capture) RoundTrip(req *http.Request) (*http.Response, error) {
	c.req = req
	return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody, Header: http.Header{}}, nil
}

func TestTheHTTPTapLeavesANotificationAlone(t *testing.T) {
	t.Parallel()
	next := &capture{}
	call := &rawCall{header: http.Header{"Mcp-Name": {"builds"}}}
	req := httptest.NewRequestWithContext(withRawCall(t.Context(), call), http.MethodPost, "http://example.com/mcp", http.NoBody)
	req.Header.Set("Mcp-Method", "notifications/cancelled")

	resp, err := (tapRoundTripper{next}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if got := next.req.Header.Get("Mcp-Name"); got != "" {
		t.Fatalf("the notification carried Mcp-Name %q", got)
	}
}

func TestHeaderValuesAreEncodedAsPythonEncodesThem(t *testing.T) {
	t.Parallel()
	cases := []struct{ value, want string }{
		{"builds", "builds"},
		{"two words", "two words"},
		{"café", "=?base64?Y2Fmw6k=?="},
		{" padded", "=?base64?IHBhZGRlZA==?="},
		{"tab\t", "=?base64?dGFiCQ==?="},
		{"=?base64?eA==?=", "=?base64?PT9iYXNlNjQ/ZUE9PT89?="},
		{"", ""},
	}
	for _, tc := range cases {
		if got := encodeHeaderValue(tc.value); got != tc.want {
			t.Errorf("encodeHeaderValue(%q) = %q, want %q", tc.value, got, tc.want)
		}
	}
}
