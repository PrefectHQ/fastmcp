package otel_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// announce adds tools until heard receives a tools/list_changed
// notification: the client opens its subscriptions/listen stream after
// Connect returns, and a change before then goes unheard.
func announce(t *testing.T, s *fastmcp.Server, heard <-chan struct{}) {
	t.Helper()
	for i := range 100 {
		fastmcp.AddTool(s, fmt.Sprintf("added_%d", i), func(context.Context, struct{}) (string, error) { return "", nil })
		select {
		case <-heard:
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("no tools/list_changed notification")
}

// The lists a subscriptions/listen stream computes to screen changes for
// its caller are not requests of their own, so they leave the stream's
// span named for its method.
func TestAListenStreamKeepsItsMethodName(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	s := newServer(r)
	web := httptest.NewServer(s.Handler())
	heard := make(chan struct{}, 1)
	c := mcp.NewClient(&mcp.Implementation{Name: "listener", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { heard <- struct{}{} },
	})
	session, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: web.URL, MaxRetries: -1},
		&mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	// A change makes the stream compute its view of the list again.
	announce(t, s, heard)
	_ = session.Close()
	// Close waits for the stream's request to end, and with it its span.
	web.Close()

	got := names(r.spans())

	if len(got) != 2 || got[0] != "server/discover" || got[1] != "subscriptions/listen" {
		t.Errorf("spans = %v, want server/discover and subscriptions/listen", got)
	}
}

// A manifest lists the server's components through its middleware, but
// is not a request, so it records no spans.
func TestAManifestRecordsNoSpans(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	s := newServer(r)
	s.Mount(childServer(), fastmcp.WithNamespace("child"))
	if _, err := s.Manifest(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := names(r.spans()); len(got) != 0 {
		t.Errorf("spans = %v, want none", got)
	}
}
