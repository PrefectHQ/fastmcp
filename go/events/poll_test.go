package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/events"
)

// discard is a logger for tests that provoke logged failures.
var discard = slog.New(slog.DiscardHandler)

type deployed struct {
	Service string `json:"service"`
}

// jsonOf returns v as compact JSON, for comparing decoded messages.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestListShowsEveryTypeSortedWithItsDeliveryAndSchemas(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts     []events.Option
		delivery string
	}{
		"push":    {nil, `["poll","push"]`},
		"no push": {[]events.Option{events.WithoutPush()}, `["poll"]`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newBuildServer(c.opts...)

			list := as[[]any](t, dial(t, s).call("events/list", nil).result["events"])

			builds := as[map[string]any](t, list[0])
			if len(list) != 1 || jsonOf(t, builds["delivery"]) != c.delivery || builds["description"] != "A CI build finished." {
				t.Fatalf("events/list = %s", jsonOf(t, list))
			}
			input := jsonOf(t, builds["inputSchema"])
			if input != `{"additionalProperties":false,"properties":{"repo":{"type":"string","x-mcp-header":"Repo"}},"type":"object"}` {
				t.Errorf("inputSchema = %s", input)
			}
		})
	}
}

func TestListOmitsTheInputSchemaOfATypeWithoutArguments(t *testing.T) {
	t.Parallel()
	x := events.New()
	events.Define[deployed](x, "deploy", events.Meta(map[string]any{"team": "ops"}))
	events.Define[deployed](x, "applied")
	s := fastmcp.New("ops", fastmcp.WithExtension(x))

	list := jsonOf(t, dial(t, s).call("events/list", nil).result["events"])

	want := `[{"delivery":["poll","push"],"name":"applied","payloadSchema":{"additionalProperties":false,"properties":{"service":{"type":"string"}},"required":["service"],"type":"object"}},` +
		`{"_meta":{"team":"ops"},"delivery":["poll","push"],"name":"deploy","payloadSchema":{"additionalProperties":false,"properties":{"service":{"type":"string"}},"required":["service"],"type":"object"}}]`
	if list != want {
		t.Fatalf("events/list =\n%s\nwant\n%s", list, want)
	}
}

// deployServer returns a server with the event type "deploy", which has
// no arguments, and the type to emit it with.
func deployServer(opts ...events.Option) (*fastmcp.Server, *events.Type[deployed]) {
	x := events.New(opts...)
	deploys := events.Define[deployed](x, "deploy")
	return fastmcp.New("ops", fastmcp.WithExtension(x)), deploys
}

func emitDeploy(t *testing.T, deploys *events.Type[deployed], service string, opts ...events.EmitOption) {
	t.Helper()
	if err := deploys.Emit(context.Background(), deployed{service}, opts...); err != nil {
		t.Fatal(err)
	}
}

func TestPollReadsTheEventsAfterTheCursor(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer(events.WithPollInterval(5 * time.Second))
	w := dial(t, s)
	emitDeploy(t, deploys, "old")
	start := w.call("events/poll", map[string]any{"name": "deploy"}).result
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.FixedZone("EST", -5*3600))
	emitDeploy(t, deploys, "api", events.WithID("d-1"), events.WithTimestamp(at), events.WithMeta(map[string]any{"by": "ci"}))

	got := w.call("events/poll", map[string]any{"name": "deploy", "cursor": start["cursor"]}).result

	if len(as[[]any](t, start["events"])) != 0 || start["nextPollMs"] != 5000.0 {
		t.Fatalf("the first poll = %s, want no events and nextPollMs 5000", jsonOf(t, start))
	}
	event := jsonOf(t, got["events"])
	want := `[{"_meta":{"by":"ci"},"data":{"service":"api"},"eventId":"d-1","name":"deploy","timestamp":"2026-12-11T06:02:03Z"}]`
	if event != want || got["cursor"] == start["cursor"] || got["hasMore"] != false || got["truncated"] != false {
		t.Fatalf("poll = %s, want events %s", jsonOf(t, got), want)
	}
}

func TestPollStopsAtMaxEventsAndResumes(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer()
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "deploy"}).result["cursor"]
	for _, service := range []string{"a", "b", "c"} {
		emitDeploy(t, deploys, service)
	}

	first := w.call("events/poll", map[string]any{"name": "deploy", "cursor": start, "maxEvents": 2}).result
	rest := w.call("events/poll", map[string]any{"name": "deploy", "cursor": first["cursor"], "maxEvents": 2}).result

	if len(as[[]any](t, first["events"])) != 2 || first["hasMore"] != true {
		t.Fatalf("first poll = %s, want 2 events and hasMore", jsonOf(t, first))
	}
	if events := as[[]any](t, rest["events"]); len(events) != 1 || rest["hasMore"] != false {
		t.Fatalf("second poll = %s, want the third event", jsonOf(t, rest))
	}
}

func TestPollReportsAGap(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cursor func(start string) string
		events int
	}{
		"foreign cursor": {func(string) string { return "elsewhere-3" }, 2},
		"cursor ahead":   {func(start string) string { return start[:len(start)-1] + "99" }, 0},
		"evicted cursor": {func(start string) string { return start }, 2},
		"not a number":   {func(start string) string { return start[:len(start)-1] + "x" }, 2},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, deploys := deployServer(events.WithLog(events.NewMemoryLog(2)))
			w := dial(t, s)
			start := as[string](t, w.call("events/poll", map[string]any{"name": "deploy"}).result["cursor"])
			for _, service := range []string{"a", "b", "c"} {
				emitDeploy(t, deploys, service)
			}

			got := w.call("events/poll", map[string]any{"name": "deploy", "cursor": c.cursor(start)}).result

			if len(as[[]any](t, got["events"])) != c.events || got["truncated"] != true {
				t.Fatalf("poll = %s, want %d events and truncated", jsonOf(t, got), c.events)
			}
		})
	}
}

func TestPollSkipsEventsOlderThanMaxAge(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer()
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "deploy"}).result["cursor"]
	emitDeploy(t, deploys, "stale", events.WithTimestamp(time.Now().Add(-time.Hour)))
	emitDeploy(t, deploys, "fresh")

	got := w.call("events/poll", map[string]any{"name": "deploy", "cursor": start, "maxAgeMs": 60_000}).result

	if events := jsonOf(t, got["events"]); got["truncated"] != true || len(as[[]any](t, got["events"])) != 1 {
		t.Fatalf("poll = %s, want only the fresh event and truncated", events)
	}
}

func TestAMaxAgePastTimeDurationKeepsEveryEvent(t *testing.T) {
	t.Parallel()
	s, deploys := deployServer()
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "deploy"}).result["cursor"]
	emitDeploy(t, deploys, "api")

	// 1e13 ms is about 317 years, more than a time.Duration holds.
	got := w.call("events/poll", map[string]any{"name": "deploy", "cursor": start, "maxAgeMs": int64(1e13)}).result

	if len(as[[]any](t, got["events"])) != 1 || got["truncated"] != false {
		t.Fatalf("poll = %s, want the event", jsonOf(t, got))
	}
}

func TestAReaderGetsAMaxAgePastTimeDurationAsTheLongest(t *testing.T) {
	t.Parallel()
	x := events.New()
	var asked time.Duration
	events.Define[deployed](x, "deploy").SetReader(func(_ context.Context, p events.Poll) (events.Batch[deployed], error) {
		asked = p.MaxAge
		return events.Batch[deployed]{Cursor: "c"}, nil
	})
	s := fastmcp.New("ops", fastmcp.WithExtension(x))

	dial(t, s).call("events/poll", map[string]any{"name": "deploy", "cursor": "c", "maxAgeMs": int64(math.MaxInt64)})

	if asked != time.Duration(math.MaxInt64) {
		t.Fatalf("the reader got max age %v", asked)
	}
}

func TestPollRefusesWhatTheEventTypeDoesNotTake(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		params map[string]any
		code   int64
	}{
		"unknown event":        {map[string]any{"name": "nope"}, events.CodeNotFound},
		"arguments for none":   {map[string]any{"name": "deploy", "arguments": map[string]any{"b": 1, "a": 2}}, jsonrpc.CodeInvalidParams},
		"invalid arguments":    {map[string]any{"name": "build.finished", "arguments": map[string]any{"repo": 7}}, jsonrpc.CodeInvalidParams},
		"unexpected arguments": {map[string]any{"name": "build.finished", "arguments": map[string]any{"branch": "x"}}, jsonrpc.CodeInvalidParams},
		"negative maxAgeMs":    {map[string]any{"name": "deploy", "maxAgeMs": -1}, jsonrpc.CodeInvalidParams},
		"zero maxEvents":       {map[string]any{"name": "deploy", "maxEvents": 0}, jsonrpc.CodeInvalidParams},
	}
	x := events.New()
	events.Define[deployed](x, "deploy")
	events.DefineFiltered(x, "build.finished", func(_ context.Context, b buildFinished, _ buildArgs) (buildFinished, bool, error) {
		return b, true, nil
	})
	s := fastmcp.New("ops", fastmcp.WithExtension(x))
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := dial(t, s).call("events/poll", c.params)

			if got.err == nil || got.err.Code != c.code {
				t.Fatalf("poll = %+v, want code %d", got, c.code)
			}
		})
	}
}

// deployReader serves "deploy" from a reader that returns batch, or err.
func deployReader(batch events.Batch[deployed], err error, opts ...events.Option) *fastmcp.Server {
	x := events.New(opts...)
	deploys := events.Define[deployed](x, "deploy")
	deploys.SetReader(func(context.Context, events.Poll) (events.Batch[deployed], error) { return batch, err })
	return fastmcp.New("ops", fastmcp.WithExtension(x))
}

func TestPollServesAReadersBatch(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := deployReader(events.Batch[deployed]{
		Events:   []events.Event[deployed]{{ID: "u-1", Timestamp: at, Data: deployed{"api"}}},
		Cursor:   "upstream-7",
		HasMore:  true,
		NextPoll: 2 * time.Second,
	}, nil)

	result := dial(t, s).call("events/poll", map[string]any{"name": "deploy", "cursor": "upstream-6"}).result
	delete(result, "_meta")
	got := jsonOf(t, result)

	want := `{"cursor":"upstream-7","events":[{"data":{"service":"api"},"eventId":"u-1","name":"deploy","timestamp":"2026-01-02T03:04:05Z"}],"hasMore":true,"nextPollMs":2000,"resultType":"complete","truncated":false}`
	if got != want {
		t.Fatalf("poll =\n%s\nwant\n%s", got, want)
	}
}

func TestPollGivesAReadersEventAnIDAndATimestamp(t *testing.T) {
	t.Parallel()
	s := deployReader(events.Batch[deployed]{Events: []events.Event[deployed]{{Data: deployed{"api"}}}}, nil)

	got := dial(t, s).call("events/poll", map[string]any{"name": "deploy", "cursor": "c"}).result
	event := as[map[string]any](t, as[[]any](t, got["events"])[0])

	if len(as[string](t, event["eventId"])) != 32 || event["timestamp"] == "" {
		t.Fatalf("event = %s, want a generated ID and a timestamp", jsonOf(t, event))
	}
	if _, ok := got["cursor"]; ok {
		t.Fatalf("poll = %s, want no cursor for a reader without one", jsonOf(t, got))
	}
}

func TestPollSendsAReadersError(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err     error
		opts    []fastmcp.ServerOption
		code    int64
		message string
	}{
		"protocol error": {&jsonrpc.Error{Code: events.CodeForbidden, Message: "no"}, nil, events.CodeForbidden, "no"},
		// Readers fail with upstream details, such as a connection string,
		// so the client never sees them, as in Python FastMCP.
		"other error":  {errors.New("dial postgres://admin:hunter2@db failed"), nil, jsonrpc.CodeInternalError, "Internal server error"},
		"masked error": {errors.New("upstream down"), []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, jsonrpc.CodeInternalError, "Internal server error"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := events.New(events.WithLogger(discard))
			deploys := events.Define[deployed](x, "deploy")
			deploys.SetReader(func(context.Context, events.Poll) (events.Batch[deployed], error) {
				return events.Batch[deployed]{}, c.err
			})
			s := fastmcp.New("ops", append(c.opts, fastmcp.WithExtension(x))...)

			got := dial(t, s).call("events/poll", map[string]any{"name": "deploy"})

			if got.err == nil || got.err.Code != c.code || got.err.Message != c.message {
				t.Fatalf("poll = %+v, want %d %q", got.err, c.code, c.message)
			}
		})
	}
}
