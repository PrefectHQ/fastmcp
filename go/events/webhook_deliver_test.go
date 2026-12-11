package events

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// subscribed returns a server delivering to a new receiver, with alice
// subscribed to every build.
func subscribed(t *testing.T, opts ...WebhookOption) (*webhookServer, *receiver) {
	t.Helper()
	r := newReceiver(t)
	s := newWebhookServer(webhooksTo(r, opts...))
	mustSubscribe(t, s, "alice", subscribeTo(r, nil))
	return s, r
}

func TestDeliveriesAreSignedEventsWithTheirCursor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r := subscribed(t)
		s.emit(t, "api")
		head, _ := s.x.Log().Head(context.Background(), "build")
		deliver(t, s)

		got := r.got()[0]
		eventID, _ := got.body["eventId"].(string)
		want := map[string]any{"eventId": eventID, "name": "build", "timestamp": got.body["timestamp"], "data": map[string]any{"repo": "api"}, "cursor": head}
		if !jsonEqual(got.body, want) || toSecond(got.body["timestamp"]) != "2000-01-01T00:00:00Z" || got.header.Get("Webhook-Id") != "msg_"+digest(aliceID(), eventID)[:32] || got.header.Get(subscriptionIDHeader) != aliceID() {
			t.Fatalf("delivered %v with headers %v", got.body, got.header)
		}
	})
}

func TestAFailedDeliveryIsRetriedWithBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r := subscribed(t)
		r.setAnswer(func(n int, _ map[string]any) int {
			if n <= 2 {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		})
		s.emit(t, "api", "web")

		deliver(t, s) // fails, retry in 5s
		deliver(t, s) // too soon
		time.Sleep(5 * time.Second)
		deliver(t, s) // fails, retry in 10s
		time.Sleep(9 * time.Second)
		deliver(t, s) // too soon
		time.Sleep(time.Second)
		deliver(t, s) // api, then web

		if got := strings.Join(r.kinds(), ","); got != "api,api,api,web" {
			t.Fatalf("delivered %s", got)
		}
		ids := []string{r.got()[0].header.Get("Webhook-Id"), r.got()[2].header.Get("Webhook-Id")}
		if ids[0] != ids[1] {
			t.Fatalf("a retry has webhook-id %s, the first attempt %s", ids[1], ids[0])
		}
	})
}

func TestRetriesBackOffNoLongerThanTwoMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := NewWebhooks()
		x := New(WithWebhooks(w))
		progress := &progressRecord{}
		for range 10 {
			w.failed(x, progress, "e", failed("timeout"))
		}
		if wait := progress.NextAttemptAt.Sub(*progress.FailedSince); wait != 2*time.Minute {
			t.Fatalf("the tenth retry waits %v", wait)
		}
	})
}

func TestAnEventIsGivenUpAfterTheRetryWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r := subscribed(t, WithRetryWindow(time.Minute))
		r.setAnswer(func(_ int, body map[string]any) int {
			if data, _ := body["data"].(map[string]any); data["repo"] == "api" {
				return http.StatusBadGateway
			}
			return http.StatusOK
		})
		s.emit(t, "api", "web")

		// Retries at 0, 20, 40, and 60 seconds, the last still inside the
		// minute; the one at 100 seconds is past it, so api is given up.
		for range 6 {
			deliver(t, s)
			time.Sleep(20 * time.Second)
		}

		if got := strings.Join(r.kinds(), ","); got != "api,api,api,api,api,web" {
			t.Fatalf("delivered %s", got)
		}
	})
}

func TestStatusesThatSayNotToRetryGiveTheEventUp(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusGone, "api,web"},
		{http.StatusRequestEntityTooLarge, "api,web"},
		{http.StatusNotFound, "api"},
		{http.StatusFound, "api"},
	}
	for _, c := range cases {
		t.Run(http.StatusText(c.status), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, r := subscribed(t)
				r.setAnswer(func(n int, _ map[string]any) int {
					if n == 1 {
						return c.status
					}
					return http.StatusOK
				})
				s.emit(t, "api", "web")
				deliver(t, s)
				if got := strings.Join(r.kinds(), ","); got != c.want {
					t.Fatalf("delivered %s, want %s", got, c.want)
				}
			})
		})
	}
}

func TestALostRangeSendsAGapFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r), WithLog(NewMemoryLog(2)))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		start, _ := s.x.Log().Head(context.Background(), "build")
		s.emit(t, "api", "web", "db")
		r.setAnswer(func(n int, _ map[string]any) int {
			if n == 1 {
				return http.StatusInternalServerError
			}
			return http.StatusOK
		})

		deliver(t, s)
		time.Sleep(5 * time.Second)
		deliver(t, s)

		got := r.got()
		if kinds := strings.Join(r.kinds(), ","); kinds != "gap,gap,web,db" || !jsonEqual(got[1].body, map[string]any{"type": "gap", "cursor": start}) || got[1].header.Get("Webhook-Id") != controlID("gap", aliceID(), start) {
			t.Fatalf("delivered %s, first %v", kinds, got[1].body)
		}
		res := mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		again := mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		if res["truncated"] != true || again["truncated"] != false {
			t.Fatalf("refreshes reported truncated %v, then %v", res["truncated"], again["truncated"])
		}
	})
}

func TestAGapTheReceiverRefusesIsGivenUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r), WithLog(NewMemoryLog(1)))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		s.emit(t, "api", "web")
		r.setAnswer(func(n int, _ map[string]any) int {
			if n == 1 {
				return http.StatusGone
			}
			return http.StatusOK
		})
		deliver(t, s)
		if got := strings.Join(r.kinds(), ","); got != "gap,web" {
			t.Fatalf("delivered %s", got)
		}
	})
}

// readerType adds the event type "feed", whose reader is read.
func readerType(s *webhookServer, read Reader[build]) {
	Define[build](s.x, "feed").SetReader(read)
}

func subscribeFeed(t *testing.T, s *webhookServer, r *receiver) {
	t.Helper()
	mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"name": "feed", "cursor": "c0"}))
}

func TestAReaderRefusalTerminatesTheSubscription(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		var refuse bool
		readerType(s, func(context.Context, Poll) (Batch[build], error) {
			if refuse {
				return Batch[build]{}, &jsonrpc.Error{Code: CodeForbidden, Message: "revoked"}
			}
			return Batch[build]{Cursor: "c0"}, nil
		})
		subscribeFeed(t, s, r)
		refuse = true

		deliver(t, s)
		deliver(t, s)

		got := r.got()
		want := map[string]any{"type": "terminated", "error": map[string]any{"code": CodeForbidden, "message": "revoked"}}
		if len(got) != 1 || !jsonEqual(got[0].body, want) {
			t.Fatalf("delivered %v, want one terminated envelope", r.kinds())
		}
		feedID := subscriptionID(`["app","https://issuer.example","alice"]`, "https://example.com/hooks", "feed", map[string]any{})
		if got[0].header.Get("Webhook-Id") != controlID("terminated", feedID, "") {
			t.Fatalf("webhook-id = %s", got[0].header.Get("Webhook-Id"))
		}
		_, rpcErr := call(t, s.handler, "alice", "events/unsubscribe", subscribeTo(r, map[string]any{"name": "feed"}))
		if rpcErr == nil || rpcErr.Code != CodeNotFound {
			t.Fatalf("unsubscribe error = %v, want -32023", rpcErr)
		}
	})
}

func TestATerminatedEnvelopeIsSentOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		var refuse bool
		readerType(s, func(context.Context, Poll) (Batch[build], error) {
			if refuse {
				return Batch[build]{}, &jsonrpc.Error{Code: CodeNotFound, Message: "gone"}
			}
			return Batch[build]{Cursor: "c0"}, nil
		})
		subscribeFeed(t, s, r)
		refuse = true
		r.setAnswer(func(int, map[string]any) int { return http.StatusServiceUnavailable })

		deliver(t, s)
		time.Sleep(time.Minute)
		deliver(t, s)

		if got := r.kinds(); len(got) != 1 {
			t.Fatalf("delivered %v, want one attempt", got)
		}
	})
}

func TestAReaderFailureLeavesTheSubscriptionForTheNextPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		var fail bool
		readerType(s, func(_ context.Context, p Poll) (Batch[build], error) {
			if fail {
				return Batch[build]{}, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "busy"}
			}
			if p.Cursor == "c0" {
				return Batch[build]{Events: []Event[build]{{ID: "e1", Data: build{Repo: "api"}}}, Cursor: "c1"}, nil
			}
			return Batch[build]{Cursor: p.Cursor}, nil
		})
		subscribeFeed(t, s, r)
		fail = true
		deliver(t, s)
		fail = false
		deliver(t, s)

		if got := strings.Join(r.kinds(), ","); got != "api" {
			t.Fatalf("delivered %s", got)
		}
	})
}

func TestABatchIsResentFromItsStartAfterAFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		readerType(s, func(_ context.Context, p Poll) (Batch[build], error) {
			if p.Cursor == "c0" {
				return Batch[build]{Events: []Event[build]{{Data: build{Repo: "api"}}, {Data: build{Repo: "web"}, Timestamp: time.Unix(1765400000, 0)}}, Cursor: "c2"}, nil
			}
			return Batch[build]{Cursor: p.Cursor}, nil
		})
		subscribeFeed(t, s, r)
		r.setAnswer(func(n int, _ map[string]any) int {
			if n == 2 {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		})

		deliver(t, s)
		time.Sleep(5 * time.Second)
		deliver(t, s)

		got := r.got()
		cursors := []any{got[0].body["cursor"], got[1].body["cursor"], got[3].body["cursor"]}
		if kinds := strings.Join(r.kinds(), ","); kinds != "api,web,api,web" || !jsonEqual(cursors, []string{"c0", "c2", "c2"}) {
			t.Fatalf("delivered %s with cursors %v", kinds, cursors)
		}
		if got[0].header.Get("Webhook-Id") != got[2].header.Get("Webhook-Id") || got[0].body["eventId"] != got[2].body["eventId"] {
			t.Fatalf("a resent event changed identity: %v, %v", got[0].body, got[2].body)
		}
		if got[3].body["timestamp"] != "2025-12-10T20:53:20Z" {
			t.Fatalf("timestamp = %v", got[3].body["timestamp"])
		}
	})
}

func TestAPassDeliversAtMostAHundredEventsToOneSubscription(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r := subscribed(t)
		for range 101 {
			s.emit(t, "api")
		}
		deliver(t, s)
		first := len(r.got())
		deliver(t, s)
		if first != 100 || len(r.got()) != 101 {
			t.Fatalf("delivered %d, then %d", first, len(r.got()))
		}
	})
}

func TestDeliveryStopsWhenTheSubscriptionEnds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		end  func(s *webhookServer, r *receiver)
	}{
		{"unsubscribed", func(s *webhookServer, _ *receiver) {
			_, _ = s.x.webhooks.store.Delete(context.Background(), collection, subscriptionKey(aliceID()))
		}},
		{"lapsed", func(s *webhookServer, _ *receiver) {
			w := s.x.webhooks
			sub, _ := w.loadSubscription(context.Background(), aliceID())
			sub.RefreshBefore = now().Add(-time.Second)
			_ = w.put(context.Background(), subscriptionKey(aliceID()), sub, time.Minute)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, r := subscribed(t)
				s.emit(t, "api", "web")
				var once sync.Once
				r.setAnswer(func(int, map[string]any) int {
					once.Do(func() { c.end(s, r) })
					return http.StatusOK
				})
				deliver(t, s)
				if got := strings.Join(r.kinds(), ","); got != "api" {
					t.Fatalf("delivered %s", got)
				}
			})
		})
	}
}

func TestDeliveryStopsWhenTheSubscriptionEndsDuringARead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		batch Batch[build]
	}{
		{"before a gap", Batch[build]{Cursor: "c2", Truncated: true}},
		{"before an event", Batch[build]{Cursor: "c2", Events: []Event[build]{{ID: "e2", Data: build{Repo: "web"}}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				var armed bool
				feedID := subscriptionID(`["app","https://issuer.example","alice"]`, "https://example.com/hooks", "feed", map[string]any{})
				readerType(s, func(_ context.Context, p Poll) (Batch[build], error) {
					if armed {
						_, _ = s.x.webhooks.store.Delete(context.Background(), collection, subscriptionKey(feedID))
						return c.batch, nil
					}
					return Batch[build]{Cursor: p.Cursor}, nil
				})
				subscribeFeed(t, s, r)
				armed = true
				deliver(t, s)
				if got := r.got(); len(got) != 0 {
					t.Fatalf("delivered %v", r.kinds())
				}
			})
		})
	}
}

func TestASubscriptionWhoseRecordIsGoneLeavesTheIndex(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _ := subscribed(t)
		w := s.x.webhooks
		_, _ = w.store.Delete(context.Background(), collection, subscriptionKey(aliceID()))
		deliver(t, s)
		entries, _ := w.index(context.Background(), eventIndex("build"))
		if len(entries) != 0 {
			t.Fatalf("index = %v", entries)
		}
	})
}

func TestASubscriptionWithoutProgressStartsFromNow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r := subscribed(t)
		_, _ = s.x.webhooks.store.Delete(context.Background(), collection, progressKey(aliceID()))
		s.emit(t, "api")
		deliver(t, s)
		s.emit(t, "web")
		deliver(t, s)
		if got := strings.Join(r.kinds(), ","); got != "web" {
			t.Fatalf("delivered %s", got)
		}
	})
}

func TestAnotherSendersTurnIsLeftAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, r := subscribed(t)
		_ = s.x.webhooks.store.Put(context.Background(), collection, "sending-"+aliceID(), json.RawMessage(`{"by":"other"}`), time.Minute)
		s.emit(t, "api")
		deliver(t, s)
		if got := r.got(); len(got) != 0 {
			t.Fatalf("delivered %v during another sender's turn", r.kinds())
		}
	})
}

func TestTheSenderDeliversOnEmitAndOnItsInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r)
		w.sender = true
		s := newWebhookServer(w)
		var moved atomic.Bool
		readerType(s, func(_ context.Context, p Poll) (Batch[build], error) {
			if p.Cursor == "c0" && moved.Load() {
				return Batch[build]{Events: []Event[build]{{ID: "f1", Data: build{Repo: "feed"}}}, Cursor: "c1"}, nil
			}
			return Batch[build]{Cursor: p.Cursor}, nil
		})
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		subscribeFeed(t, s, r)
		if err := s.x.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		s.emit(t, "api")
		synctest.Wait()
		moved.Store(true)
		time.Sleep(6 * time.Second)
		synctest.Wait()

		if err := s.x.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(r.kinds(), ","); got != "api,feed" {
			t.Fatalf("delivered %s", got)
		}
	})
}

func TestDeliverWebhooksNeedsWebhookDelivery(t *testing.T) {
	t.Parallel()
	if err := New().DeliverWebhooks(context.Background()); err == nil || err.Error() != "events: webhook delivery is not configured" {
		t.Fatalf("err = %v", err)
	}
}

func TestNewWebhooksRefusesAnEmptyLeaseRange(t *testing.T) {
	t.Parallel()
	cases := []struct{ minTTL, maxTTL time.Duration }{{0, time.Hour}, {2 * time.Hour, time.Hour}}
	for _, c := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewWebhooks(WithLeases(%v, %v)) did not panic", c.minTTL, c.maxTTL)
				}
			}()
			NewWebhooks(WithLeases(c.minTTL, c.maxTTL))
		}()
	}
}

func TestASlowReceiverDoesNotHoldUpOtherSubscriptions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r, WithWebhookTimeout(time.Hour))
		w.sender = true
		s := newWebhookServer(w)
		mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"delivery": map[string]any{"mode": "webhook", "url": "https://example.com/slow", "secret": r.secret}}))
		mustSubscribe(t, s, "bob", subscribeTo(r, nil))
		// From here, alice's receiver takes every delivery and never
		// answers until the test ends.
		release := make(chan struct{})
		r.handler = http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/slow" {
				<-release
				return
			}
			r.record(rw, req)
		})
		if err := s.x.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			close(release)
			_ = s.x.Stop(context.Background())
		})

		s.emit(t, "api")
		synctest.Wait()
		s.emit(t, "web")
		synctest.Wait()

		if got := strings.Join(r.kinds(), ","); got != "api,web" {
			t.Fatalf("bob got %s while alice's receiver hung, want api,web", got)
		}
	})
}

func TestOneClientSendsToAFewOfItsSubscriptionsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r, WithWebhookTimeout(time.Hour)))
		for n := range 6 {
			url := fmt.Sprintf("https://example.com/slow%d", n)
			mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"delivery": map[string]any{"mode": "webhook", "url": url, "secret": r.secret}}))
		}
		// Every receiver holds its delivery until the test ends.
		var holding atomic.Int64
		release := make(chan struct{})
		r.handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			holding.Add(1)
			<-release
		})
		s.emit(t, "api")
		done := make(chan error, 1)
		go func() { done <- s.x.DeliverWebhooks(context.Background()) }()

		synctest.Wait()
		held := holding.Load()
		close(release)

		if err := <-done; err != nil || held != sendersPerPrincipal {
			t.Fatalf("%d deliveries held at once, want %d; DeliverWebhooks = %v", held, sendersPerPrincipal, err)
		}
	})
}
