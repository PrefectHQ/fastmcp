package client_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// feedState is what an eventFeed's scripts remember between requests.
type feedState struct {
	lists    atomic.Int32
	closings atomic.Int32
	// failRelists makes every listing after the first fail.
	failRelists bool
	// held, when set, receives a value when a poll from cursor "h1"
	// starts to hang.
	held chan<- struct{}
}

type wireEventType struct {
	Name        string         `json:"name"`
	Delivery    []string       `json:"delivery"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

type listParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor"`
}

type listResult struct {
	mcp.ResultBase
	Events     []wireEventType `json:"events"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// repoHeader is an input schema whose repo argument travels in the
// header Mcp-Param-<token>.
func repoHeader(token string) map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"repo": map[string]any{"type": "string", "x-mcp-header": token},
	}}
}

// list serves events/list in two pages: the push scripts of
// events_test.go first; then "polled" and "pollflood", which offer only
// polls; "headed" and "shifty", with a header argument, and
// "pollheaded", which also offers only polls; and "malformed", whose
// header annotation sits on the schema's root, which a client must drop.
func (f eventFeed) list(_ context.Context, p *listParams) (*listResult, error) {
	pushed := []string{"poll", "push"}
	if p.Cursor == "" {
		var page []wireEventType
		for _, name := range []string{"builds", "finite", "revoked", "dropped", "flood", "quiet", "silent", "fading", "erring", "café", "closing", "unpushable"} {
			page = append(page, wireEventType{Name: name, Delivery: pushed})
		}
		return &listResult{Events: page, NextCursor: "2"}, nil
	}
	shifty := "Old"
	if f.state != nil && f.state.lists.Add(1) > 1 {
		if f.state.failRelists {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the listing is down"}
		}
		shifty = "New"
	}
	return &listResult{Events: []wireEventType{
		{Name: "polled", Delivery: []string{"poll"}},
		{Name: "pollflood", Delivery: []string{"poll"}},
		{Name: "pollheaded", Delivery: []string{"poll"}, InputSchema: repoHeader("Repo")},
		{Name: "headed", Delivery: pushed, InputSchema: repoHeader("Repo")},
		{Name: "shifty", Delivery: pushed, InputSchema: repoHeader(shifty)},
		{Name: "malformed", Delivery: pushed, InputSchema: map[string]any{"type": "object", "x-mcp-header": "Root"}},
	}}, nil
}

// checkHeaders refuses an HTTP request whose Mcp-Name is not name, as
// Python FastMCP encodes it, or whose Mcp-Param header for repo does not
// match the argument.
func (f eventFeed) checkHeaders(ctx context.Context, name string, args map[string]any) error {
	if fastmcp.Transport(ctx) != "streamable-http" {
		return nil
	}
	headers := fastmcp.Headers(ctx)
	mismatch := &jsonrpc.Error{Code: -32020, Message: "a header does not match"}
	encoded := map[string]string{"café": "=?base64?Y2Fmw6k=?="}[name]
	if headers.Get("Mcp-Name") != cmp.Or(encoded, name) {
		return mismatch
	}
	token := map[string]string{"headed": "Repo", "pollheaded": "Repo", "shifty": "New"}[name]
	if token != "" && headers.Get("Mcp-Param-"+token) != fmt.Sprint(args["repo"]) {
		return mismatch
	}
	return nil
}

type pollParams struct {
	mcp.ParamsBase
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Cursor    *string        `json:"cursor"`
}

type pollResult struct {
	mcp.ResultBase
	Events     []map[string]any `json:"events"`
	Cursor     string           `json:"cursor"`
	Truncated  bool             `json:"truncated,omitempty"`
	HasMore    bool             `json:"hasMore"`
	NextPollMs int              `json:"nextPollMs"`
}

// poll serves events/poll. For "polled", "pollheaded", and "unpushable":
// from no cursor, no events at "p0"; from p0, events 1 and 2 at "p2", with
// more to come; from p2, event 2 again and event 3 at "p3"; from p3,
// nothing. From "h", no events at "h1", with more to come; from h1, no
// answer until the request or the test ends. "pollflood" sends more events
// than a subscription holds, and any other name is NotFound.
func (f eventFeed) poll(ctx context.Context, p *pollParams) (*pollResult, error) {
	if err := f.checkHeaders(ctx, p.Name, p.Arguments); err != nil {
		return nil, err
	}
	event := func(n int) map[string]any {
		return map[string]any{"eventId": strconv.Itoa(n), "name": p.Name, "timestamp": "2026-12-10T00:00:00Z", "data": map[string]any{"n": n}}
	}
	switch {
	case p.Name == "pollflood":
		var events []map[string]any
		for n := range 1100 {
			events = append(events, event(n))
		}
		return &pollResult{Events: events, Cursor: "f"}, nil
	case p.Name != "polled" && p.Name != "pollheaded" && p.Name != "unpushable":
		return nil, &jsonrpc.Error{Code: -32023, Message: "no event " + p.Name}
	case p.Cursor == nil:
		return &pollResult{Cursor: "p0"}, nil
	case *p.Cursor == "h":
		return &pollResult{Cursor: "h1", HasMore: true}, nil
	case *p.Cursor == "h1":
		if f.state.held != nil {
			f.state.held <- struct{}{}
		}
		select {
		case <-ctx.Done():
		case <-f.testDone:
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the poll was abandoned"}
	case *p.Cursor == "p0":
		return &pollResult{Events: []map[string]any{event(1), event(2)}, Cursor: "p2", HasMore: true}, nil
	case *p.Cursor == "p2":
		return &pollResult{Events: []map[string]any{event(2), event(3)}, Cursor: "p3", NextPollMs: 5000}, nil
	default:
		return &pollResult{Cursor: *p.Cursor, NextPollMs: 5000}, nil
	}
}

// collect returns the IDs and cursors of the next n events.
func collect(sub *client.EventSubscription, n int) string {
	var got []string
	for range n {
		event := <-sub.Events()
		got = append(got, event.ID+"@"+event.Cursor)
	}
	return strings.Join(got, " ")
}

func TestAnEventTypeWithoutPushIsPolled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, eventServer(t), client.WithEventsExtension())
		sub, err := c.SubscribeEvents(t.Context(), "polled", nil, "")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()

		// The second poll repeats event 2, which the client drops; only
		// the last event of a batch moves the cursor.
		if got := collect(sub, 3); got != "1@p0 2@p2 3@p3" {
			t.Fatalf("got %s", got)
		}
	})
}

func TestARefusedStreamFallsBackToPolls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, eventServer(t), client.WithEventsExtension())
		sub, err := c.SubscribeEvents(t.Context(), "unpushable", nil, "")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()

		if got := collect(sub, 1); got != "1@p0" {
			t.Fatalf("got %s", got)
		}
	})
}

func TestListEventsDropsATypeWithAMalformedHeader(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())

	types, err := c.ListEvents(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, et := range types {
		names = append(names, et.Name)
	}
	if got := strings.Join(names[len(names)-3:], " "); got != "pollheaded headed shifty" || len(names) != 17 {
		t.Fatalf("got %d types, ending %s", len(names), got)
	}
}

// httpEventClient connects over HTTP to an event server.
func httpEventClient(t *testing.T) *client.Client {
	t.Helper()
	web := httptest.NewServer(eventServer(t).Handler())
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL), client.WithEventsExtension())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestEventRequestsCarryTheirHeadersOverHTTP(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args map[string]any
	}{
		{"an event name that is not header-safe", nil},
		{"headed", map[string]any{"repo": "fastmcp"}},
		{"shifty", map[string]any{"repo": "fastmcp"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name := tc.name
			if tc.args == nil {
				name = "café"
			}
			c := httpEventClient(t)

			sub, err := c.SubscribeEvents(t.Context(), name, tc.args, "")
			if err != nil {
				t.Fatal(err)
			}

			if got := collect(sub, 1); got != "1@c1" {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestAStreamClosedByTheServerIsOpenedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, eventServer(t), client.WithEventsExtension())
		sub, err := c.SubscribeEvents(t.Context(), "closing", nil, "")
		if err != nil {
			t.Fatal(err)
		}

		if got := collect(sub, 1); got != "1@c1" {
			t.Fatalf("got %s", got)
		}
	})
}

// garbledStreams serves h, except that it answers every events/stream
// with an SSE event that is not JSON-RPC, and counts them.
func garbledStreams(h http.Handler, count *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") != "events/stream" {
			h.ServeHTTP(w, r)
			return
		}
		count.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: not json\n\n")
	})
}

func TestATransportErrorEndsTheSubscription(t *testing.T) {
	t.Parallel()
	var streams atomic.Int32
	web := httptest.NewServer(garbledStreams(eventServer(t).Handler(), &streams))
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL), client.WithEventsExtension())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	_, err = c.SubscribeEvents(t.Context(), "finite", nil, "")

	if err == nil || streams.Load() != 1 {
		t.Fatalf("got %v after %d streams", err, streams.Load())
	}
}

func TestListEventsNeedsTheExtension(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t))

	_, err := c.ListEvents(t.Context())

	if !errors.Is(err, client.ErrEventsNotNegotiated) {
		t.Fatalf("got %v", err)
	}
}

// failingRelistClient connects over HTTP to an event server whose
// listings after the first fail.
func failingRelistClient(t *testing.T) *client.Client {
	t.Helper()
	s := started(t, fastmcp.WithExtension(eventFeed{testDone: t.Context().Done(), state: &feedState{failRelists: true}}))
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL), client.WithEventsExtension())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestHeadersTheServerStillRefusesEndTheSubscription(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		connect func(*testing.T) *client.Client
		want    string
	}{
		{"headed", httpEventClient, "a header does not match"},
		{"pollheaded", httpEventClient, "a header does not match"},
		{"headed", failingRelistClient, "the listing is down"},
		{"pollheaded", failingRelistClient, "the listing is down"},
	}
	for _, tc := range cases {
		t.Run(tc.name+" "+tc.want, func(t *testing.T) {
			t.Parallel()
			c := tc.connect(t)

			// Without the repo argument, the header is missing.
			_, err := c.SubscribeEvents(t.Context(), tc.name, nil, "")

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestPollsCarryTheirHeadersOverHTTP(t *testing.T) {
	t.Parallel()
	c := httpEventClient(t)

	sub, err := c.SubscribeEvents(t.Context(), "pollheaded", map[string]any{"repo": "fastmcp"}, "p0")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	if got := collect(sub, 2); got != "1@p0 2@p2" {
		t.Fatalf("got %s", got)
	}
}

func TestClosingAPolledSubscriptionStopsAFullBatch(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())
	sub, err := c.SubscribeEvents(t.Context(), "pollflood", nil, "")
	if err != nil {
		t.Fatal(err)
	}

	// The reader takes nothing, so the batch waits for room.
	sub.Close()

	if sub.Err() != nil {
		t.Fatalf("got %v", sub.Err())
	}
}

// brokenListing is an events extension whose listing fails, or never
// ends, by mode.
type brokenListing struct {
	fastmcp.BaseExtension
	endless bool
}

func (brokenListing) Identifier() string { return "io.modelcontextprotocol/events" }

func (b brokenListing) Methods() []fastmcp.Method {
	return []fastmcp.Method{fastmcp.CustomMethod("events/list", func(_ context.Context, p *listParams) (*listResult, error) {
		if b.endless {
			return &listResult{NextCursor: p.Cursor + "x"}, nil
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the listing is down"}
	})}
}

func TestSubscribeEventsFailsWhenTheListingDoes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		endless bool
		want    string
	}{
		{"an error", false, "the listing is down"},
		{"no end", true, "more than 250 pages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := connect(t, started(t, fastmcp.WithExtension(brokenListing{endless: tc.endless})), client.WithEventsExtension())

			_, err := c.SubscribeEvents(t.Context(), "finite", nil, "")

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
