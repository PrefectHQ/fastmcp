package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/events"
)

// listed encodes to a JSON array, though its schema is an object's.
type listed struct {
	Items []string `json:"items"`
}

func (l listed) MarshalJSON() ([]byte, error) { return json.Marshal(l.Items) }

// measured holds a number that may not encode.
type measured struct {
	Value float64 `json:"value"`
}

// failingLog is a memory log whose appends fail.
type failingLog struct{ *events.MemoryLog }

func (failingLog) Append(context.Context, string, events.Record) error {
	return errors.New("disk full")
}

func TestEmitRefusesWhatItCannotLog(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		emit func(x *events.Extension) error
		want string
	}{
		"a type with a reader": {func(x *events.Extension) error {
			d := events.Define[deployed](x, "deploy")
			d.SetReader(func(context.Context, events.Poll) (events.Batch[deployed], error) {
				return events.Batch[deployed]{}, nil
			})
			return d.Emit(context.Background(), deployed{"api"})
		}, "read from an upstream"},
		"a payload that is not an object": {func(x *events.Extension) error {
			return events.Define[listed](x, "list").Emit(context.Background(), listed{[]string{"a"}})
		}, "must encode to a JSON object"},
		"a payload that does not encode": {func(x *events.Extension) error {
			return events.Define[measured](x, "measure").Emit(context.Background(), measured{math.Inf(1)})
		}, "unsupported value"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := c.emit(events.New()); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Emit = %v, want %q", err, c.want)
			}
		})
	}
}

func TestEmitReportsALogThatFails(t *testing.T) {
	t.Parallel()
	x := events.New(events.WithLog(failingLog{events.NewMemoryLog(1)}))

	err := events.Define[deployed](x, "deploy").Emit(t.Context(), deployed{"api"})

	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Emit = %v", err)
	}
}

func TestATypeKnowsItsNameAndItsExtensionItsLog(t *testing.T) {
	t.Parallel()
	log := events.NewMemoryLog(1)
	x := events.New(events.WithLog(log))

	if name := events.Define[deployed](x, "deploy").Name(); name != "deploy" || x.Log() != log || x.Identifier() != events.ExtensionID {
		t.Fatalf("name %q, log %v, identifier %q", name, x.Log(), x.Identifier())
	}
}

func TestAReadersEventThatDoesNotEncodeFailsThePoll(t *testing.T) {
	t.Parallel()
	x := events.New(events.WithLogger(discard))
	measures := events.Define[measured](x, "measure")
	measures.SetReader(func(context.Context, events.Poll) (events.Batch[measured], error) {
		return events.Batch[measured]{Events: []events.Event[measured]{{Data: measured{math.NaN()}}}}, nil
	})
	s := fastmcp.New("ops", fastmcp.WithExtension(x))

	got := dial(t, s).call("events/poll", map[string]any{"name": "measure", "cursor": "c"})

	if got.err == nil || got.err.Code != jsonrpc.CodeInternalError {
		t.Fatalf("poll = %+v, want an internal error", got)
	}
}

func TestAFilterSeesTheArgumentsAndCanChangeTheEvent(t *testing.T) {
	t.Parallel()
	x := events.New()
	builds := events.DefineFiltered(x, "build.finished", func(_ context.Context, b buildFinished, a buildArgs) (buildFinished, bool, error) {
		b.Status += " for " + a.Repo
		return b, a.Repo == b.Repo, nil
	})
	builds.SetReader(func(_ context.Context, p events.Poll) (events.Batch[buildFinished], error) {
		if p.Arguments["repo"] != "api" {
			return events.Batch[buildFinished]{}, errors.New("the reader did not get the arguments")
		}
		return events.Batch[buildFinished]{Events: []events.Event[buildFinished]{
			{Data: buildFinished{"web", "ok"}}, {Data: buildFinished{"api", "ok"}},
		}}, nil
	})
	s := fastmcp.New("ci", fastmcp.WithExtension(x))

	got := dial(t, s).call("events/poll", map[string]any{"name": "build.finished", "cursor": "c", "arguments": map[string]any{"repo": "api"}})

	if events := jsonOf(t, got.result["events"]); !strings.Contains(events, `"data":{"repo":"api","status":"ok for api"}`) || strings.Contains(events, "web") {
		t.Fatalf("events = %s %v", events, got.err)
	}
}

func TestALoggedEventTheFilterCannotReadFailsThePoll(t *testing.T) {
	t.Parallel()
	log := events.NewMemoryLog(10)
	x := events.New(events.WithLog(log), events.WithLogger(discard))
	events.DefineFiltered(x, "build.finished", func(_ context.Context, b buildFinished, _ buildArgs) (buildFinished, bool, error) {
		return b, true, nil
	})
	s := fastmcp.New("ci", fastmcp.WithExtension(x))
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "build.finished"}).result["cursor"]
	_ = log.Append(t.Context(), "build.finished", events.Record{ID: "x", Data: json.RawMessage(`{"repo":5}`)})

	got := w.call("events/poll", map[string]any{"name": "build.finished", "cursor": start})

	if got.err == nil || got.err.Code != jsonrpc.CodeInternalError {
		t.Fatalf("poll = %+v, want an internal error", got)
	}
}

// refusingFilterServer returns a server whose event type "build.finished"
// has a filter that refuses every caller with -32024, and the type.
func refusingFilterServer(t *testing.T) (*fastmcp.Server, *events.Type[buildFinished]) {
	t.Helper()
	x := events.New()
	builds := events.DefineFiltered(x, "build.finished", func(context.Context, buildFinished, buildArgs) (buildFinished, bool, error) {
		return buildFinished{}, false, &jsonrpc.Error{Code: events.CodeForbidden, Message: "not your builds"}
	})
	return fastmcp.New("ci", fastmcp.WithExtension(x)), builds
}

func TestAFilterThatRefusesTheCallerFailsAPoll(t *testing.T) {
	t.Parallel()
	s, builds := refusingFilterServer(t)
	w := dial(t, s)
	start := w.call("events/poll", map[string]any{"name": "build.finished"}).result["cursor"]
	emit(t, builds, buildFinished{"api", "ok"})

	got := w.call("events/poll", map[string]any{"name": "build.finished", "cursor": start})

	if got.err == nil || got.err.Code != events.CodeForbidden || got.err.Message != "not your builds" {
		t.Fatalf("poll = %+v, want -32024", got.err)
	}
}

func TestAFilterThatRefusesTheCallerEndsAStream(t *testing.T) {
	t.Parallel()
	s, builds := refusingFilterServer(t)
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "build.finished"})
	w.frame("active")
	emit(t, builds, buildFinished{"api", "ok"})

	terminated := w.frame("terminated")

	if as[map[string]any](t, terminated["error"])["code"] != float64(events.CodeForbidden) {
		t.Fatalf("terminated = %v, want -32024", terminated)
	}
}
