package events_test

import (
	"context"
	"errors"
	"maps"
	"math"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/events"
)

const subscriptionID = "io.modelcontextprotocol/subscriptionId"

// frame reads the next message and fails unless it is the frame
// notifications/events/<kind> of the subscription with request ID 1.
func (w *wire) frame(kind string) map[string]any {
	w.t.Helper()
	m := w.read()
	if m.method != "notifications/events/"+kind {
		w.t.Fatalf("got %s %v %v %v, want the %s frame", m.method, m.params, m.result, m.err, kind)
	}
	if meta, _ := m.params["_meta"].(map[string]any); meta[subscriptionID] != 1.0 {
		w.t.Fatalf("%s frame %v does not name the subscription", kind, m.params)
	}
	return m.params
}

func TestAStreamSendsActiveThenEachEmittedEvent(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer()
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy"})
	active := w.frame("active")
	emitDeploy(t, deploys, "api", events.WithID("d-1"), events.WithMeta(map[string]any{"by": "ci", subscriptionID: "spoofed"}))

	event := w.frame("event")

	if active["heartbeatMs"] != 30000.0 || active["truncated"] != false || active["cursor"] == nil {
		t.Fatalf("active = %v", active)
	}
	if event["eventId"] != "d-1" || event["name"] != "deploy" || event["cursor"] == active["cursor"] || as[map[string]any](t, event["_meta"])["by"] != "ci" {
		t.Fatalf("event = %v", event)
	}
}

func TestAStreamFromACursorReplaysTheBacklog(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer()
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "deploy"}).result["cursor"]
	emitDeploy(t, deploys, "a")
	emitDeploy(t, deploys, "b")
	w.send("events/stream", map[string]any{"name": "deploy", "cursor": start})

	active := w.frame("active")
	first := w.frame("event")
	last := w.frame("event")

	// A client that stops partway through the backlog still holds the
	// position it asked from.
	if active["cursor"] != start || first["cursor"] != start || last["cursor"] == start {
		t.Fatalf("cursors: active %v, first %v, last %v; start %v", active["cursor"], first["cursor"], last["cursor"], start)
	}
}

func TestAStreamReadsALongBacklogInTurns(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer()
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "deploy"}).result["cursor"]
	for range 501 {
		emitDeploy(t, deploys, "a")
	}
	w.send("events/stream", map[string]any{"name": "deploy", "cursor": start})
	w.frame("active")

	cursors := map[any]int{}
	for range 501 {
		cursors[w.frame("event")["cursor"]]++
	}

	// The first turn's 500 events but its last carry the start cursor.
	if cursors[start] != 499 || len(cursors) != 3 {
		t.Fatalf("cursor counts = %v", cursors)
	}
}

func TestAStreamGrantsAHeartbeatWithinBounds(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		asked any
		want  float64
	}{
		"default":            {nil, 30000},
		"too fast":           {5, 1000},
		"too slow":           {3_600_000, 60000},
		"in range":           {2500, 2500},
		"past time.Duration": {int64(math.MaxInt64), 60000},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := deployServer()
			params := map[string]any{"name": "deploy"}
			if c.asked != nil {
				params["heartbeatMs"] = c.asked
			}
			w := dial(t, s)
			w.send("events/stream", params)

			if got := w.frame("active")["heartbeatMs"]; got != c.want {
				t.Fatalf("heartbeatMs = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAQuietStreamSendsHeartbeats(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _ := deployServer(events.WithPollInterval(time.Hour))
		w := dial(t, s)
		w.send("events/stream", map[string]any{"name": "deploy", "heartbeatMs": 1000})
		active := w.frame("active")
		opened := time.Now()

		first := w.frame("heartbeat")
		second := w.frame("heartbeat")

		if first["cursor"] != active["cursor"] || second["cursor"] != active["cursor"] || time.Since(opened) != 2*time.Second {
			t.Fatalf("heartbeats %v and %v after %v", first, second, time.Since(opened))
		}
		w.cancel()
	})
}

// scriptedReader serves "deploy" from a reader that returns, on its
// n-th call, the n-th of results, and then nothing.
func scriptedReader(results ...func() (events.Batch[deployed], error)) *fastmcp.Server {
	x := events.New(events.WithPollInterval(time.Millisecond), events.WithLogger(discard))
	deploys := events.Define[deployed](x, "deploy")
	var calls atomic.Int64
	deploys.SetReader(func(context.Context, events.Poll) (events.Batch[deployed], error) {
		n := int(calls.Add(1)) - 1
		if n < len(results) {
			return results[n]()
		}
		return events.Batch[deployed]{Cursor: "end"}, nil
	})
	return fastmcp.New("ops", fastmcp.WithExtension(x))
}

func batch(cursor string, truncated bool, services ...string) func() (events.Batch[deployed], error) {
	return func() (events.Batch[deployed], error) {
		b := events.Batch[deployed]{Cursor: cursor, Truncated: truncated}
		for _, s := range services {
			b.Events = append(b.Events, events.Event[deployed]{ID: s, Data: deployed{s}})
		}
		return b, nil
	}
}

func failure(err error) func() (events.Batch[deployed], error) {
	return func() (events.Batch[deployed], error) { return events.Batch[deployed]{}, err }
}

func TestAStreamReportsAReadersFailureAndKeepsGoing(t *testing.T) {
	t.Parallel()
	s := scriptedReader(batch("c1", false), failure(errors.New("redis NOAUTH secret-token")), batch("c2", false, "api"))
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy", "cursor": "c0"})
	w.frame("active")

	failed := w.frame("error")
	event := w.frame("event")

	if want := map[string]any{"code": float64(jsonrpc.CodeInternalError), "message": "Internal error"}; !maps.Equal(as[map[string]any](t, failed["error"]), want) || event["eventId"] != "api" {
		t.Fatalf("error frame %v, then %v", failed, event)
	}
	w.cancel()
}

func TestAStreamReportsAGapAsAnotherActiveFrame(t *testing.T) {
	t.Parallel()
	s := scriptedReader(batch("c1", false), batch("c5", true, "api"), batch("c6", true))
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy", "cursor": "c0"})
	w.frame("active")

	withEvents := w.frame("active")
	w.frame("event")
	empty := w.frame("active")

	// A gap whose events are still to come keeps the position before
	// them; one with none moves to the batch's cursor.
	if withEvents["truncated"] != true || withEvents["cursor"] != "c1" || empty["cursor"] != "c6" {
		t.Fatalf("gap frames %v and %v", withEvents, empty)
	}
	w.cancel()
}

func TestAStreamEndsWhenAReadEndsTheSubscription(t *testing.T) {
	t.Parallel()
	s := scriptedReader(batch("c1", false), failure(&jsonrpc.Error{Code: events.CodeForbidden, Message: "revoked"}))
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy", "cursor": "c0"})
	w.frame("active")

	terminated := w.frame("terminated")
	response := w.read()

	if as[map[string]any](t, terminated["error"])["message"] != "revoked" || response.err != nil || response.result["resultType"] != "complete" {
		t.Fatalf("terminated %v, then %+v", terminated, response)
	}
}

func TestAStreamFailsWhenItsFirstReadFails(t *testing.T) {
	t.Parallel()
	s := scriptedReader(failure(&jsonrpc.Error{Code: events.CodeForbidden, Message: "no"}))

	got := dial(t, s).call("events/stream", map[string]any{"name": "deploy"})

	if got.err == nil || got.err.Code != events.CodeForbidden {
		t.Fatalf("events/stream = %+v, want -32024", got)
	}
}

func TestAStreamIsRefusedWhenPushIsOff(t *testing.T) {
	t.Parallel()
	s, _ := deployServer(events.WithoutPush())

	got := dial(t, s).call("events/stream", map[string]any{"name": "deploy"})

	if got.err == nil || got.err.Code != events.CodeUnsupported {
		t.Fatalf("events/stream = %+v, want -32026", got)
	}
}

func TestAStreamRefusesBadLimits(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]any{
		"zero heartbeat":    {"name": "deploy", "heartbeatMs": 0},
		"negative max age":  {"name": "deploy", "maxAgeMs": -5},
		"unknown arguments": {"name": "deploy", "arguments": map[string]any{"x": 1}},
	}
	s, _ := deployServer()
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := dial(t, s).call("events/stream", params)

			if got.err == nil || got.err.Code != jsonrpc.CodeInvalidParams {
				t.Fatalf("events/stream = %+v, want -32602", got.err)
			}
		})
	}
}

func TestShutdownEndsAnOpenStream(t *testing.T) {
	t.Parallel()
	s, _ := deployServer()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy"})
	w.frame("active")

	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// Clients read -32000 as a stream cut off, and open it again.
	if got := w.read(); got.err == nil || got.err.Code != -32000 {
		t.Fatalf("the stream ended with %+v, want -32000", got)
	}
}

func TestAStreamEndsWhenTheClientCancelsIt(t *testing.T) {
	t.Parallel()
	s, _ := deployServer()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy"})
	w.frame("active")

	w.cancel()

	// Shutdown waits for every handler, so it returns only once the
	// stream's has.
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
