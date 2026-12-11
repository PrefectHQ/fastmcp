package events

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// aliceID is the ID of alice's subscription to every build at the test
// URL.
func aliceID() string {
	who := `["app","https://issuer.example","alice"]`
	return subscriptionID(who, "https://example.com/hooks", "build", map[string]any{})
}

func TestASubscriptionReceivesEmittedEventsInOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		s.emit(t, "api", "web", "db")

		deliver(t, s)

		if got := strings.Join(r.kinds(), ","); got != "api,web,db" {
			t.Fatalf("delivered %s, want api,web,db", got)
		}
	})
}

func TestSubscribeAnswersWithTheSubscriptionAndItsLease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))

		res := mustSubscribe(t, s, "alice", subscribeTo(r, nil))

		want := map[string]any{
			"id":            aliceID(),
			"refreshBefore": res["refreshBefore"],
			"cursor":        res["cursor"],
			"truncated":     false,
			"resultType":    "complete",
		}
		if !jsonEqual(res, want) || res["cursor"] == nil || toSecond(res["refreshBefore"]) != "2000-01-01T01:00:00Z" {
			t.Fatalf("result = %v, want %v", res, want)
		}
	})
}

// toSecond returns the time a result field names, in whole seconds:
// adding to an index waits a random few milliseconds.
func toSecond(v any) string {
	s, _ := v.(string)
	at, _ := time.Parse(time.RFC3339Nano, s)
	return at.Truncate(time.Second).Format(time.RFC3339)
}

func jsonEqual(a, b any) bool {
	return string(mustJSON(a)) == string(mustJSON(b))
}

func TestARefreshReportsHowDeliveryIsGoing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		s.emit(t, "api")
		r.setAnswer(func(int, map[string]any) int { return 503 })
		deliver(t, s)
		time.Sleep(time.Second)

		res := mustSubscribe(t, s, "alice", subscribeTo(r, nil))

		status, _ := res["deliveryStatus"].(map[string]any)
		want := map[string]any{"active": true, "lastError": "http_5xx", "failedSince": status["failedSince"]}
		if !jsonEqual(status, want) || toSecond(status["failedSince"]) != "2000-01-01T00:00:00Z" || toSecond(res["refreshBefore"]) != "2000-01-01T01:00:01Z" {
			t.Fatalf("result = %v, want deliveryStatus %v", res, want)
		}
	})
}

func TestARefreshReportsTheLastDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		s.emit(t, "api")
		deliver(t, s)

		res := mustSubscribe(t, s, "alice", subscribeTo(r, nil))

		status, _ := res["deliveryStatus"].(map[string]any)
		want := map[string]any{"active": true, "lastDeliveryAt": status["lastDeliveryAt"]}
		if !jsonEqual(status, want) || toSecond(status["lastDeliveryAt"]) != "2000-01-01T00:00:00Z" {
			t.Fatalf("deliveryStatus = %v, want %v", res["deliveryStatus"], want)
		}
	})
}

func TestSubscribeClampsTheLeaseToTheConfiguredRange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		ttlMs any
		want  string
	}{
		{"none", nil, "2000-01-01T01:00:00Z"},
		{"too short", 1, "2000-01-01T00:01:00Z"},
		{"in range", 600000, "2000-01-01T00:10:00Z"},
		{"too long", 86400000, "2000-01-01T01:00:00Z"},
		{"past time.Duration", int64(math.MaxInt64), "2000-01-01T01:00:00Z"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				res := mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"ttlMs": c.ttlMs}))
				if toSecond(res["refreshBefore"]) != c.want {
					t.Fatalf("refreshBefore = %v, want %s", res["refreshBefore"], c.want)
				}
			})
		})
	}
}

func TestSubscribeRefusesBadRequests(t *testing.T) {
	t.Parallel()
	good := map[string]any{"url": "https://example.com/hooks", "secret": testSecret}
	target := func(k, v string) map[string]any {
		d := map[string]any{"url": good["url"], "secret": good["secret"]}
		d[k] = v
		return d
	}
	cases := []struct {
		name   string
		params map[string]any
		code   int64
		want   string
	}{
		{"no delivery", map[string]any{"name": "build"}, jsonrpc.CodeInvalidParams, "delivery is required"},
		{"push mode", map[string]any{"name": "build", "delivery": target("mode", "push")}, jsonrpc.CodeInvalidParams, `delivery.mode must be "webhook"`},
		{"negative ttl", map[string]any{"name": "build", "delivery": good, "ttlMs": -1}, jsonrpc.CodeInvalidParams, "ttlMs must not be negative"},
		{"negative age", map[string]any{"name": "build", "delivery": good, "maxAgeMs": -1}, jsonrpc.CodeInvalidParams, "maxAgeMs must not be negative"},
		{"array arguments", map[string]any{"name": "build", "delivery": good, "arguments": []int{1}}, jsonrpc.CodeInvalidParams, "arguments must be an object"},
		{"unknown event", map[string]any{"name": "deploy", "delivery": good}, CodeNotFound, "Unknown event: deploy"},
		{"http url", map[string]any{"name": "build", "delivery": target("url", "http://example.com/hooks")}, jsonrpc.CodeInvalidParams, "delivery.url must be an https URL"},
		{"no host", map[string]any{"name": "build", "delivery": target("url", "https:///hooks")}, jsonrpc.CodeInvalidParams, "delivery.url must be an https URL"},
		{"bad url", map[string]any{"name": "build", "delivery": target("url", "https://exa mple.com")}, jsonrpc.CodeInvalidParams, "delivery.url must be an https URL"},
		{"bad secret", map[string]any{"name": "build", "delivery": target("secret", "hunter2")}, jsonrpc.CodeInvalidParams, "delivery.secret: A webhook secret starts with whsec_"},
		{"bad arguments", map[string]any{"name": "build", "delivery": good, "arguments": map[string]any{"repo": 5}}, jsonrpc.CodeInvalidParams, "Invalid arguments for build"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				_, rpcErr := call(t, s.handler, "alice", "events/subscribe", c.params)
				if rpcErr == nil || rpcErr.Code != c.code || !strings.Contains(rpcErr.Message, c.want) {
					t.Fatalf("error = %v, want %d %q", rpcErr, c.code, c.want)
				}
			})
		})
	}
}

func TestWebhookMethodsRequireAnAuthenticatedClient(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"events/subscribe", "events/unsubscribe"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				x := New(WithWebhooks(webhooksTo(r)), WithoutSources())
				Define[build](x, "build")
				h := fastmcp.New("ci", fastmcp.WithExtension(x)).Handler()
				_, rpcErr := call(t, h, "", method, subscribeTo(r, nil))
				if rpcErr == nil || rpcErr.Code != CodeForbidden || rpcErr.Message != "Webhook delivery requires an authenticated client" {
					t.Fatalf("error = %v, want -32024", rpcErr)
				}
			})
		})
	}
}

func TestSubscribeVerifiesTheEndpointOncePerClientAndURL(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"arguments": map[string]any{"repo": "api"}}))
		mustSubscribe(t, s, "bob", subscribeTo(r, nil))
		if r.challenges != 2 {
			t.Fatalf("challenges = %d, want one for alice and one for bob", r.challenges)
		}
	})
}

func TestSubscribeFailsWhenTheEndpointIsNotVerified(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		setup  func(r *receiver)
		reason string
	}{
		{"wrong echo", func(r *receiver) { r.echo = func(string) string { return "nope" } }, "challenge_failed"},
		{"unreachable", func(r *receiver) { _ = r.ln.Close() }, "connection_refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				c.setup(r)
				_, rpcErr := call(t, s.handler, "alice", "events/subscribe", subscribeTo(r, nil))
				if rpcErr == nil || rpcErr.Code != CodeCallbackEndpointError || !jsonEqual(rpcErr.Data, map[string]any{"reason": c.reason}) {
					t.Fatalf("error = %v, want -32027 %s", rpcErr, c.reason)
				}
				_, rpcErr = call(t, s.handler, "alice", "events/unsubscribe", subscribeTo(r, nil))
				if rpcErr == nil || rpcErr.Code != CodeNotFound {
					t.Fatalf("unsubscribe error = %v, want -32023: nothing was stored", rpcErr)
				}
			})
		})
	}
}

func TestSubscribeLimitsVerificationsPerHostPerMinute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r, WithMaxVerificationsPerHost(1)))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))

		_, rpcErr := call(t, s.handler, "bob", "events/subscribe", subscribeTo(r, nil))
		if rpcErr == nil || rpcErr.Code != CodeResourceExhausted || !jsonEqual(rpcErr.Data, map[string]any{"limit": "verifications", "max": 1}) {
			t.Fatalf("error = %v, want -32025 verifications", rpcErr)
		}
		time.Sleep(time.Minute)
		mustSubscribe(t, s, "bob", subscribeTo(r, nil))
	})
}

func TestSubscribeLimitsSubscriptionsPerClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r, WithMaxSubscriptionsPerClient(1)))
		api := subscribeTo(r, map[string]any{"arguments": map[string]any{"repo": "api"}})
		web := subscribeTo(r, map[string]any{"arguments": map[string]any{"repo": "web"}})
		mustSubscribe(t, s, "alice", api)

		_, rpcErr := call(t, s.handler, "alice", "events/subscribe", web)
		if rpcErr == nil || rpcErr.Code != CodeResourceExhausted || !jsonEqual(rpcErr.Data, map[string]any{"limit": "subscriptions", "max": 1}) {
			t.Fatalf("error = %v, want -32025 subscriptions", rpcErr)
		}
		mustSubscribe(t, s, "alice", api)
		mustSubscribe(t, s, "bob", web)
		if _, rpcErr := call(t, s.handler, "alice", "events/unsubscribe", api); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		mustSubscribe(t, s, "alice", web)
	})
}

func TestAFailedSubscribeGivesBackItsPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r, WithMaxSubscriptionsPerClient(1), WithMaxVerificationsPerHost(0)))
		r.echo = func(string) string { return "nope" }
		if _, rpcErr := call(t, s.handler, "alice", "events/subscribe", subscribeTo(r, nil)); rpcErr == nil {
			t.Fatal("subscribe succeeded without the echo")
		}
		r.echo = nil
		mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"arguments": map[string]any{"repo": "web"}}))
	})
}

func TestUnsubscribeStopsDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		res, rpcErr := call(t, s.handler, "alice", "events/unsubscribe", map[string]any{"name": "build", "delivery": map[string]any{"url": "https://example.com/hooks"}})
		if rpcErr != nil || !jsonEqual(res, map[string]any{"resultType": "complete"}) {
			t.Fatalf("unsubscribe = %v, %v", res, rpcErr)
		}
		s.emit(t, "api")
		deliver(t, s)
		if got := r.got(); len(got) != 0 {
			t.Fatalf("delivered %v after unsubscribe", got)
		}
	})
}

func TestUnsubscribeRefusesBadRequests(t *testing.T) {
	t.Parallel()
	url := map[string]any{"url": "https://example.com/hooks"}
	cases := []struct {
		name   string
		params map[string]any
		code   int64
		want   string
	}{
		{"no delivery", map[string]any{"name": "build"}, jsonrpc.CodeInvalidParams, "delivery is required"},
		{"array arguments", map[string]any{"name": "build", "delivery": url, "arguments": []int{1}}, jsonrpc.CodeInvalidParams, "arguments must be an object"},
		{"unknown event", map[string]any{"name": "deploy", "delivery": url}, CodeNotFound, "Unknown event: deploy"},
		{"no subscription", map[string]any{"name": "build", "delivery": url}, CodeNotFound, "No such subscription"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				_, rpcErr := call(t, s.handler, "alice", "events/unsubscribe", c.params)
				if rpcErr == nil || rpcErr.Code != c.code || !strings.Contains(rpcErr.Message, c.want) {
					t.Fatalf("error = %v, want %d %q", rpcErr, c.code, c.want)
				}
			})
		})
	}
}

func TestSubscribeFromACursorReplaysTheEventsAfterIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		cursor, _ := s.x.Log().Head(context.Background(), "build")
		s.emit(t, "api", "web")

		res := mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"cursor": cursor}))
		deliver(t, s)

		if got := strings.Join(r.kinds(), ","); got != "api,web" || res["cursor"] != cursor || res["truncated"] != false {
			t.Fatalf("delivered %s with result %v", got, res)
		}
	})
}

func TestSubscribeFromALostCursorStartsAtTheOldestEventAndReportsTheGap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r), WithLog(NewMemoryLog(1)))
		s.emit(t, "api", "web")

		res := mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"cursor": "gone-0"}))
		deliver(t, s)

		if got := strings.Join(r.kinds(), ","); got != "gap,web" || res["truncated"] != true {
			t.Fatalf("delivered %s with result %v", got, res)
		}
	})
}

func TestSubscribeFromAnAgedOutCursorStartsAtTheHead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		cursor, _ := s.x.Log().Head(context.Background(), "build")
		s.emit(t, "api")
		time.Sleep(time.Minute)

		res := mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"cursor": cursor, "maxAgeMs": 1000}))
		head, _ := s.x.Log().Head(context.Background(), "build")
		deliver(t, s)

		if len(r.got()) != 0 || res["truncated"] != true || res["cursor"] != head {
			t.Fatalf("delivered %v with result %v", r.kinds(), res)
		}
	})
}

func TestSubscribeRefusesAnEventTypeWithoutACursor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		live := Define[build](s.x, "live")
		live.SetReader(func(context.Context, Poll) (Batch[build], error) { return Batch[build]{}, nil })

		_, rpcErr := call(t, s.handler, "alice", "events/subscribe", subscribeTo(r, map[string]any{"name": "live"}))

		want := "'live' keeps no cursor, so it cannot be delivered by webhook; poll or push it instead"
		if rpcErr == nil || rpcErr.Code != CodeUnsupported || rpcErr.Message != want {
			t.Fatalf("error = %v, want -32026", rpcErr)
		}
	})
}

// refusingType adds an event type, "guarded", whose reader returns
// refuse's error once refuse is set.
func refusingType(s *webhookServer) func(error) {
	var refusal error
	guarded := Define[build](s.x, "guarded")
	guarded.SetReader(func(context.Context, Poll) (Batch[build], error) {
		if refusal != nil {
			return Batch[build]{}, refusal
		}
		return Batch[build]{Cursor: "c"}, nil
	})
	return func(err error) { refusal = err }
}

func TestASubscribeTheReaderRefusesFails(t *testing.T) {
	t.Parallel()
	for _, cursor := range []string{"", "c0"} {
		t.Run("cursor "+cursor, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				refusingType(s)(&jsonrpc.Error{Code: CodeForbidden, Message: "no"})
				_, rpcErr := call(t, s.handler, "alice", "events/subscribe", subscribeTo(r, map[string]any{"name": "guarded", "cursor": cursor}))
				if rpcErr == nil || rpcErr.Code != CodeForbidden || rpcErr.Message != "no" {
					t.Fatalf("error = %v", rpcErr)
				}
			})
		})
	}
}

func TestARefreshTheReaderRefusesFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		code int64
		kept bool
	}{
		{"terminal", &jsonrpc.Error{Code: CodeForbidden, Message: "revoked"}, CodeForbidden, false},
		{"transient", &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "busy"}, jsonrpc.CodeInternalError, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				s := newWebhookServer(webhooksTo(r))
				refuse := refusingType(s)
				guarded := subscribeTo(r, map[string]any{"name": "guarded"})
				mustSubscribe(t, s, "alice", guarded)
				refuse(c.err)

				_, rpcErr := call(t, s.handler, "alice", "events/subscribe", guarded)
				_, unsubErr := call(t, s.handler, "alice", "events/unsubscribe", guarded)

				if rpcErr == nil || rpcErr.Code != c.code || (unsubErr == nil) != c.kept {
					t.Fatalf("refresh error = %v, unsubscribe error = %v", rpcErr, unsubErr)
				}
			})
		})
	}
}

func TestARefreshAfterLostProgressStartsAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r)
		s := newWebhookServer(w)
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		_, _ = w.store.Delete(context.Background(), collection, progressKey(aliceID()))

		res := mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		s.emit(t, "api")
		deliver(t, s)

		if res["deliveryStatus"] == nil || strings.Join(r.kinds(), ",") != "api" {
			t.Fatalf("result %v, delivered %v", res, r.kinds())
		}
	})
}

func TestReadersSeeTheSubscriberDuringSubscribeAndDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		var seen []fastmcp.VerifiedToken
		watched := Define[build](s.x, "watched")
		watched.SetReader(func(ctx context.Context, _ Poll) (Batch[build], error) {
			token, _ := Subscriber(ctx)
			seen = append(seen, *token)
			return Batch[build]{Cursor: "c"}, nil
		})
		mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"name": "watched"}))
		deliver(t, s)

		want := []fastmcp.VerifiedToken{
			{Token: "alice", ClientID: "app", Subject: "alice", Scopes: []string{"read"}, Claims: map[string]any{"iss": "https://issuer.example"}},
			{ClientID: "app", Subject: "alice", Scopes: []string{"read"}, Claims: map[string]any{"iss": "https://issuer.example"}},
		}
		if !jsonEqual(seen, want) {
			t.Fatalf("readers saw %+v, want %+v", seen, want)
		}
	})
}

func TestSubscriberIsAbsentOutsideRequestsAndDeliveries(t *testing.T) {
	t.Parallel()
	if token, ok := Subscriber(context.Background()); ok || token != nil {
		t.Fatalf("Subscriber = %v, %v", token, ok)
	}
}

func TestIdentityKeepsEveryPartOfTheTokenButTheBearer(t *testing.T) {
	t.Parallel()
	token := &fastmcp.VerifiedToken{Token: "secret", ClientID: "c", ExpiresAt: time.Unix(1765400000, 0), Resource: "https://api.example", OriginalClientID: "o"}
	var stored identity
	if err := json.Unmarshal(mustJSON(identityOf(token)), &stored); err != nil {
		t.Fatal(err)
	}
	want := &fastmcp.VerifiedToken{ClientID: "c", Scopes: []string{}, Claims: map[string]any{}, ExpiresAt: time.Unix(1765400000, 0), Resource: "https://api.example", OriginalClientID: "o"}
	if got := stored.token(); !jsonEqual(got, want) {
		t.Fatalf("token = %+v, want %+v", got, want)
	}
}

// ownBuilds defines on x the event type "owned", whose filter keeps only
// the builds of the repo named for the caller: the token's subject in a
// request, and the subscriber's during webhook delivery.
func ownBuilds(x *Extension) *Type[build] {
	return DefineFiltered(x, "owned", func(ctx context.Context, b build, _ buildFilter) (build, bool, error) {
		token, ok := Subscriber(ctx)
		return b, ok && token.Subject == b.Repo, nil
	})
}

func TestAFilterSeesWhoAsksOnPollAndOnWebhookDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		s := newWebhookServer(webhooksTo(r))
		owned := ownBuilds(s.x)
		start, err := s.x.Log().Head(t.Context(), "owned")
		if err != nil {
			t.Fatal(err)
		}
		mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"name": "owned", "cursor": start}))
		for _, repo := range []string{"alice", "bob"} {
			if err := owned.Emit(t.Context(), build{Repo: repo}); err != nil {
				t.Fatal(err)
			}
		}

		polled, rpcErr := call(t, s.handler, "alice", "events/poll", map[string]any{"name": "owned", "cursor": start})
		deliver(t, s)

		raw, _ := json.Marshal(polled["events"])
		if got := string(raw); rpcErr != nil || !strings.Contains(got, `"alice"`) || strings.Contains(got, `"bob"`) || strings.Join(r.kinds(), ",") != "alice" {
			t.Fatalf("polled %s %v; delivered %v", got, rpcErr, r.kinds())
		}
	})
}
