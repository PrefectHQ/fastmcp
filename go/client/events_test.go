package client_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type streamParams struct {
	mcp.ParamsBase
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Cursor    string         `json:"cursor"`
}

// eventFeed is an events extension whose events/stream follows a script
// by event name:
//
// Only the events of builds carry _meta of their own.
//
//	builds     two notifications that are not frames, a frame that is not
//	           an event, active from the cursor asked for, or "c0"; then events
//	           1 to arguments.count, event n at cursor "c<n>", with a
//	           heartbeat at "hb" after them; then holds the stream open
//	           until the client ends it
//	finite     active, one event, a heartbeat at "hb", and the end of the
//	           stream
//	revoked    active, then terminated with Forbidden
//	dropped    active, then terminated with no error
//	flood      active, then more events than the client holds
//	quiet      the end of the stream before it is active
//	silent     holds the stream open and sends nothing
//	fading     from no cursor: active with a heartbeat every second, event
//	           1, and nothing more; from a cursor: active, events 1 and 2,
//	           and the end of the stream
//	erring     active, an error frame, event 1, and the end of the stream
//	café       as finite
//	headed     active, event 1, and the end of the stream, once the
//	           Mcp-Param-Repo header matches arguments.repo over HTTP
//	shifty     as headed, with the header Mcp-Param-New, which the
//	           server's first listing names Mcp-Param-Old
//	closing    the error -32000 the first time, then as finite
//	unpushable Unsupported
//	anything   NotFound
//
// Over HTTP, each events/stream and events/poll must carry the event's
// name in Mcp-Name, encoded as Python FastMCP encodes it. events_poll_test.go
// has the listing and the polls.
//
// A stream held open also ends when the test does: the SDK cancels a
// call in the background, so a client can close before the server hears
// of it, and a stdio server waits for its handlers.
type eventFeed struct {
	fastmcp.BaseExtension
	testDone <-chan struct{}
	// opened, when set, receives the cursor of each stream opened.
	opened chan<- string
	// state counts what a script must remember; nil starts it at zero.
	state *feedState
}

func (eventFeed) Identifier() string { return "io.modelcontextprotocol/events" }

func (f eventFeed) Methods() []fastmcp.Method {
	return []fastmcp.Method{
		fastmcp.CustomMethod("events/stream", f.stream),
		fastmcp.CustomMethod("events/list", f.list),
		fastmcp.CustomMethod("events/poll", f.poll),
	}
}

func (f eventFeed) stream(ctx context.Context, p *streamParams) (*emptyResult, error) {
	id, err := strconv.ParseInt(fastmcp.RequestID(ctx), 10, 64)
	if err != nil {
		return nil, err
	}
	if f.opened != nil {
		f.opened <- p.Cursor
	}
	if err := f.checkHeaders(ctx, p.Name, p.Arguments); err != nil {
		return nil, err
	}
	send := func(kind string, fields map[string]any) {
		meta := map[string]any{"io.modelcontextprotocol/subscriptionId": id}
		if p.Name == "builds" {
			meta["trace"] = "t"
		}
		fields["_meta"] = meta
		_ = fastmcp.SendNotification(ctx, "notifications/events/"+kind, fields)
	}
	event := func(n int) {
		send("event", map[string]any{"eventId": strconv.Itoa(n), "name": p.Name, "timestamp": "2026-12-10T00:00:00Z", "data": map[string]any{"n": n}, "cursor": fmt.Sprintf("c%d", n)})
	}
	switch p.Name {
	case "builds":
		_ = fastmcp.SendNotification(ctx, "notifications/events/stray", []int{1})
		_ = fastmcp.SendNotification(ctx, "notifications/events/stray", map[string]any{})
		send("event", map[string]any{"eventId": 7})
		send("active", map[string]any{"cursor": cmpOr(p.Cursor, "c0"), "heartbeatMs": 30000, "truncated": p.Cursor == "gone"})
		count, _ := p.Arguments["count"].(float64)
		for n := 1; n <= int(count); n++ {
			event(n)
		}
		send("heartbeat", map[string]any{"cursor": "hb"})
		f.hold(ctx)
	case "finite":
		send("active", map[string]any{"cursor": "c0"})
		event(1)
		send("heartbeat", map[string]any{"cursor": "hb"})
	case "revoked":
		send("active", map[string]any{"cursor": "c0"})
		send("terminated", map[string]any{"error": map[string]any{"code": -32024, "message": "forbidden"}})
	case "dropped":
		send("active", map[string]any{"cursor": "c0"})
		send("terminated", map[string]any{})
	case "flood":
		send("active", map[string]any{"cursor": "c0"})
		for n := 1; n <= 1025; n++ {
			event(n)
		}
		f.hold(ctx)
	case "quiet":
	case "silent":
		f.hold(ctx)
	case "fading":
		send("active", map[string]any{"cursor": cmpOr(p.Cursor, "c0"), "heartbeatMs": 1000})
		event(1)
		if p.Cursor == "" {
			f.hold(ctx)
			break
		}
		event(2)
	case "erring":
		send("active", map[string]any{"cursor": "c0"})
		send("error", map[string]any{"error": map[string]any{"code": -32603, "message": "a source failed"}})
		event(1)
	case "café", "headed", "shifty":
		send("active", map[string]any{"cursor": "c0"})
		event(1)
		send("heartbeat", map[string]any{"cursor": "hb"})
	case "closing":
		if f.state.closings.Add(1) == 1 {
			return nil, &jsonrpc.Error{Code: -32000, Message: "connection closed"}
		}
		send("active", map[string]any{"cursor": "c0"})
		event(1)
	case "unpushable":
		return nil, &jsonrpc.Error{Code: -32026, Message: "push is not offered"}
	default:
		return nil, &jsonrpc.Error{Code: -32023, Message: "no event " + p.Name}
	}
	return &emptyResult{}, nil
}

// hold returns when the request or the test ends.
func (f eventFeed) hold(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-f.testDone:
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func eventServer(t *testing.T) *fastmcp.Server {
	t.Helper()
	return started(t, fastmcp.WithExtension(eventFeed{testDone: t.Context().Done(), state: &feedState{}}))
}

func TestSubscribeEventsDeliversTheServersEvents(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, eventServer(t), client.WithEventsExtension())

			sub, err := c.SubscribeEvents(t.Context(), "builds", map[string]any{"count": 2}, "")
			if err != nil {
				t.Fatal(err)
			}
			first, second := <-sub.Events(), <-sub.Events()
			sub.Close()

			got := fmt.Sprintf("%s %s %s %v %s %s %v", first.ID, first.Cursor, first.Data, first.Meta, second.ID, second.Cursor, sub.Err())
			if want := `1 c1 {"n":1} map[trace:t] 2 c2 <nil>`; got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}

func TestSubscribeEventsResumesFromACursor(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())

	sub, err := c.SubscribeEvents(t.Context(), "builds", nil, "gone")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	if !sub.Truncated() {
		t.Fatal("the server's gap was not reported")
	}
}

func TestAnEventSubscriptionEnds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
	}{
		{"finite", "<nil> at hb"},
		{"revoked", "forbidden at c0"},
		{"dropped", "subscription terminated at c0"},
		{"flood", client.ErrEventBacklogFull.Error() + " at c1024"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := connect(t, eventServer(t), client.WithEventsExtension())
			sub, err := c.SubscribeEvents(t.Context(), tc.name, nil, "")
			if err != nil {
				t.Fatal(err)
			}

			<-sub.Done()

			if got := fmt.Sprintf("%v at %s", sub.Err(), sub.Cursor()); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAnEventWithoutMetaOfItsOwnHasNone(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())
	sub, err := c.SubscribeEvents(t.Context(), "finite", nil, "")
	if err != nil {
		t.Fatal(err)
	}

	if event := <-sub.Events(); event.Meta != nil {
		t.Fatalf("got meta %v", event.Meta)
	}
}

func TestSubscribeEventsReturnsTheServersRefusal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
	}{
		{"missing", "no event missing"},
		{"quiet", "before confirming it"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := connect(t, eventServer(t), client.WithEventsExtension())

			_, err := c.SubscribeEvents(t.Context(), tc.name, nil, "")

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSubscribeEventsEndsWithItsContext(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())
	ctx, cancel := context.WithCancel(t.Context())
	sub, err := c.SubscribeEvents(ctx, "builds", nil, "")
	if err != nil {
		t.Fatal(err)
	}

	cancel()
	<-sub.Done()

	if _, open := <-sub.Events(); open || sub.Err() != nil {
		t.Fatalf("open %v, err %v", open, sub.Err())
	}
}

func TestSubscribeEventsFailsWhenItsContextHasEnded(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := c.SubscribeEvents(ctx, "builds", nil, "")

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestRawFeaturesNeedATappedTransport(t *testing.T) {
	t.Parallel()
	s := eventServer(t)
	c, err := client.Connect(t.Context(), opaque{s.InMemory()}, client.WithEventsExtension())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	_, subErr := c.SubscribeEvents(t.Context(), "builds", nil, "")
	_, taskErr := c.CallToolTask(t.Context(), "anything", nil)

	if !errors.Is(subErr, client.ErrRawUnsupported) || !errors.Is(taskErr, client.ErrRawUnsupported) {
		t.Fatalf("got %v, %v", subErr, taskErr)
	}
}

// opaque hides a transport's type, as a transport of the caller's own is.
type opaque struct{ mcp.Transport }

func TestWithTimeoutLeavesAnEventStreamOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, eventServer(t), client.WithEventsExtension(), client.WithTimeout(time.Second))
		sub, err := c.SubscribeEvents(t.Context(), "builds", map[string]any{"count": 1}, "")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()

		time.Sleep(time.Minute)

		if event := <-sub.Events(); event.ID != "1" || sub.Err() != nil {
			t.Fatalf("got %+v, %v", event, sub.Err())
		}
	})
}
