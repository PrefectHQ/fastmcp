package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// watchedEventServer is eventServer whose streams report the cursor they
// open from on the returned channel.
func watchedEventServer(t *testing.T) (*fastmcp.Server, <-chan string) {
	t.Helper()
	opened := make(chan string, 8)
	return started(t, fastmcp.WithExtension(eventFeed{testDone: t.Context().Done(), opened: opened, state: &feedState{}})), opened
}

// drain returns what arrives on ch until it is empty.
func drain(ch <-chan string) []string {
	var got []string
	for {
		select {
		case v := <-ch:
			got = append(got, v)
		default:
			return got
		}
	}
}

func TestASilentStreamIsOpenedAgainFourTimes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, opened := watchedEventServer(t)
		c := connect(t, s, client.WithEventsExtension())
		start := time.Now()

		_, err := c.SubscribeEvents(t.Context(), "silent", nil, "")

		// Five streams of 90s each, with backoffs of at least 0.5, 1, 2,
		// and 4 seconds between them.
		if err == nil || !strings.Contains(err.Error(), "went quiet") || time.Since(start) < 457500*time.Millisecond {
			t.Fatalf("got %v after %v", err, time.Since(start))
		}
		if got := len(drain(opened)); got != 5 {
			t.Fatalf("opened %d streams", got)
		}
	})
}

func TestAStreamThatGoesQuietResumesFromItsCursor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, opened := watchedEventServer(t)
		c := connect(t, s, client.WithEventsExtension())
		sub, err := c.SubscribeEvents(t.Context(), "fading", nil, "")
		if err != nil {
			t.Fatal(err)
		}

		var ids []string
		for event := range sub.Events() {
			ids = append(ids, event.ID)
		}

		// The second stream sends event 1 again, which the client drops.
		got := fmt.Sprint(ids, drain(opened), sub.Err())
		if got != "[1 2] [ c1] <nil>" {
			t.Fatalf("got %s", got)
		}
	})
}

func TestSubscribeEventsStopsReconnectingWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, eventServer(t), client.WithEventsExtension())
		// The first stream goes quiet at 90s, and the client waits at least
		// half a second before the next.
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second+100*time.Millisecond)
		defer cancel()

		_, err := c.SubscribeEvents(ctx, "silent", nil, "")

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestAnErrorFrameIsLoggedAndTheStreamGoesOn(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	c := connect(t, eventServer(t), client.WithEventsExtension(),
		client.WithClientOptions(func(o *mcp.ClientOptions) { o.Logger = logger }))
	sub, err := c.SubscribeEvents(t.Context(), "erring", nil, "")
	if err != nil {
		t.Fatal(err)
	}

	var ids []string
	for event := range sub.Events() {
		ids = append(ids, event.ID)
	}

	if fmt.Sprint(ids) != "[1]" || !strings.Contains(logs.String(), "a source failed") {
		t.Fatalf("got %v, logs %s", ids, logs.String())
	}
}

// cutOnce serves h, except that it cuts off the first events/stream
// response after its active frame, before the response.
func cutOnce(h http.Handler) http.Handler {
	var cut atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Method != "events/stream" || !cut.CompareAndSwap(false, true) {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/events/active\",\"params\":{\"cursor\":\"c0\",\"_meta\":{\"io.modelcontextprotocol/subscriptionId\":%s}}}\n\n", msg.ID)
	})
}

func TestAStreamCutOffOverHTTPIsOpenedAgain(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(cutOnce(eventServer(t).Handler()))
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL), client.WithEventsExtension())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	sub, err := c.SubscribeEvents(t.Context(), "finite", nil, "")
	if err != nil {
		t.Fatal(err)
	}

	var ids []string
	for event := range sub.Events() {
		ids = append(ids, event.ID)
	}

	if fmt.Sprint(ids, sub.Err()) != "[1] <nil>" {
		t.Fatalf("got %v, %v", ids, sub.Err())
	}
}

func TestSubscribeEventsNeedsTheExtensionOnBothSides(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		s    *fastmcp.Server
		opts []client.Option
	}{
		{"a client that did not opt in", eventServer(t), nil},
		{"a server without the extension", started(t), []client.Option{client.WithEventsExtension()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := connect(t, tc.s, tc.opts...)

			_, err := c.SubscribeEvents(t.Context(), "finite", nil, "")

			if !errors.Is(err, client.ErrEventsNotNegotiated) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestALongStreamDeliversEveryEvent(t *testing.T) {
	t.Parallel()
	c := connect(t, eventServer(t), client.WithEventsExtension())
	// More events than the client remembers IDs of.
	sub, err := c.SubscribeEvents(t.Context(), "builds", map[string]any{"count": 1100}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	var last *client.Event
	for range 1100 {
		last = <-sub.Events()
	}

	if last.ID != "1100" {
		t.Fatalf("the last event was %s", last.ID)
	}
}
