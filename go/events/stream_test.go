package events_test

import (
	"context"
	"encoding/json"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/events"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type buildFinished struct {
	Repo   string `json:"repo"`
	Status string `json:"status"`
}

type buildArgs struct {
	Repo string `json:"repo,omitempty" mcpheader:"Repo"`
}

// newBuildServer returns a server whose events extension offers the
// event type "build.finished", filtered by repo, built with opts.
func newBuildServer(opts ...events.Option) (*fastmcp.Server, *events.Type[buildFinished]) {
	x := events.New(opts...)
	builds := events.DefineFiltered(x, "build.finished", func(_ context.Context, b buildFinished, a buildArgs) (buildFinished, bool, error) {
		return b, a.Repo == "" || a.Repo == b.Repo, nil
	}, events.Description("A CI build finished."))
	return fastmcp.New("ci", fastmcp.WithExtension(x)), builds
}

// subscribe connects a client to s over tr and subscribes it to the
// builds of repo, from cursor.
func subscribe(t *testing.T, tr fastmcptest.Transport, s *fastmcp.Server, repo, cursor string) *client.EventSubscription {
	t.Helper()
	c := tr.Connect(t, s, client.WithEventsExtension())
	var args map[string]any
	if repo != "" {
		args = map[string]any{"repo": repo}
	}
	sub, err := c.SubscribeEvents(t.Context(), "build.finished", args, cursor)
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	t.Cleanup(sub.Close)
	return sub
}

func emit(t *testing.T, builds *events.Type[buildFinished], b buildFinished, opts ...events.EmitOption) {
	t.Helper()
	if err := builds.Emit(context.Background(), b, opts...); err != nil {
		t.Fatalf("Emit: %v", err)
	}
}

func next(t *testing.T, sub *client.EventSubscription) buildFinished {
	t.Helper()
	e, ok := <-sub.Events()
	if !ok {
		t.Fatalf("the subscription ended: %v", sub.Err())
	}
	var b buildFinished
	if err := json.Unmarshal(e.Data, &b); err != nil {
		t.Fatalf("decoding %s: %v", e.Data, err)
	}
	return b
}

func TestAStreamDeliversEmittedEventsTheFilterKeeps(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			s, builds := newBuildServer()
			sub := subscribe(t, tr, s, "api", "")
			emit(t, builds, buildFinished{"web", "ok"})
			emit(t, builds, buildFinished{"api", "failed"}, events.WithID("b-2"))
			if got := next(t, sub); got != (buildFinished{"api", "failed"}) {
				t.Errorf("event = %+v, want the api build", got)
			}
		})
	}
}

func TestPollingDeliversEventsWhenPushIsOff(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			s, builds := newBuildServer(events.WithoutPush(), events.WithPollInterval(0))
			sub := subscribe(t, tr, s, "", "")
			emit(t, builds, buildFinished{"web", "ok"})
			if got := next(t, sub); got != (buildFinished{"web", "ok"}) {
				t.Errorf("event = %+v, want the web build", got)
			}
		})
	}
}
