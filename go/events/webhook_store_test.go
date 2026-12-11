package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/prefectlabs/fastmcp-go/store"
)

// A faultyStore is a memory store that fails one operation: the failAt-th
// it sees, counting from one, with zero for none. It counts every
// operation, so a run with failAt zero says how many a scenario makes.
type faultyStore struct {
	store.Store
	mu     sync.Mutex
	count  int
	failAt int
	// dropPrefix, when set, makes every Put to a key with that prefix
	// report success without storing anything.
	dropPrefix string
}

var errStore = errors.New("the store is down")

func newFaultyStore() *faultyStore { return &faultyStore{Store: store.NewMemory()} }

func (s *faultyStore) fails() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	return s.count == s.failAt
}

// arm makes the nth operation from now fail.
func (s *faultyStore) arm(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failAt = s.count + n
}

// counted returns how many operations ran since the count was at start.
func (s *faultyStore) since(start int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count - start
}

func (s *faultyStore) now() int { return s.since(0) }

func (s *faultyStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if s.fails() {
		return nil, false, errStore
	}
	return s.Store.Get(ctx, collection, key)
}

func (s *faultyStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if s.fails() {
		return errStore
	}
	if s.dropPrefix != "" && strings.HasPrefix(key, s.dropPrefix) {
		return nil
	}
	return s.Store.Put(ctx, collection, key, value, ttl)
}

func (s *faultyStore) Delete(ctx context.Context, collection, key string) (bool, error) {
	if s.fails() {
		return false, errStore
	}
	return s.Store.Delete(ctx, collection, key)
}

// opsOf returns how many store operations step makes in a fresh
// scenario that setup prepares.
func opsOf(t *testing.T, setup func(t *testing.T, fs *faultyStore) func()) int {
	t.Helper()
	var n int
	synctest.Test(t, func(t *testing.T) {
		fs := newFaultyStore()
		step := setup(t, fs)
		start := fs.now()
		step()
		n = fs.since(start)
	})
	return n
}

func TestAStoreFailureFailsASubscribe(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		refresh bool
	}{{"new", false}, {"refresh", true}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var r *receiver
			var s *webhookServer
			var rpcErr *jsonrpc.Error
			setup := func(t *testing.T, fs *faultyStore) func() {
				t.Helper()
				t.Helper()
				r = newReceiver(t)
				s = newWebhookServer(webhooksTo(r, WithWebhookStore(fs)), WithLogger(slog.New(slog.DiscardHandler)))
				if c.refresh {
					mustSubscribe(t, s, "alice", subscribeTo(r, nil))
				}
				return func() { _, rpcErr = call(t, s.handler, "alice", "events/subscribe", subscribeTo(r, nil)) }
			}
			ops := opsOf(t, setup)
			for k := 1; k <= ops; k++ {
				synctest.Test(t, func(t *testing.T) {
					fs := newFaultyStore()
					step := setup(t, fs)
					fs.arm(k)
					step()
					if rpcErr == nil || rpcErr.Code != jsonrpc.CodeInternalError || rpcErr.Message != "Internal server error" {
						t.Fatalf("failing store operation %d of %d: error = %v", k, ops, rpcErr)
					}
					mustSubscribe(t, s, "alice", subscribeTo(r, nil))
				})
			}
		})
	}
}

func TestAStoreFailureAtTheSubscriptionLimitFailsASubscribe(t *testing.T) {
	t.Parallel()
	var r *receiver
	var s *webhookServer
	var rpcErr *jsonrpc.Error
	setup := func(t *testing.T, fs *faultyStore) func() {
		t.Helper()
		r = newReceiver(t)
		s = newWebhookServer(webhooksTo(r, WithWebhookStore(fs), WithMaxSubscriptionsPerClient(1)), WithLogger(slog.New(slog.DiscardHandler)))
		mustSubscribe(t, s, "alice", subscribeTo(r, map[string]any{"arguments": map[string]any{"repo": "api"}}))
		return func() { _, rpcErr = call(t, s.handler, "alice", "events/subscribe", subscribeTo(r, nil)) }
	}
	ops := opsOf(t, setup)
	for k := 1; k <= ops; k++ {
		synctest.Test(t, func(t *testing.T) {
			fs := newFaultyStore()
			step := setup(t, fs)
			fs.arm(k)
			step()
			if rpcErr == nil || rpcErr.Code != jsonrpc.CodeInternalError && rpcErr.Code != CodeResourceExhausted {
				t.Fatalf("failing store operation %d of %d: error = %v", k, ops, rpcErr)
			}
		})
	}
}

func TestARefusalOnRefreshIsReportedWhenForgettingFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		fs := newFaultyStore()
		w := webhooksTo(r, WithWebhookStore(fs))
		s := newWebhookServer(w)
		refusingType(s)(&jsonrpc.Error{Code: CodeForbidden, Message: "revoked"})
		fs.arm(1)
		err := w.recheck(context.Background(), s.x.registration("guarded"), nil, &progressRecord{Cursor: "c"}, "sub_1", "p")
		if !errors.Is(err, errStore) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAStoreFailureFailsAnUnsubscribe(t *testing.T) {
	t.Parallel()
	var s *webhookServer
	var rpcErr *jsonrpc.Error
	setup := func(t *testing.T, fs *faultyStore) func() {
		t.Helper()
		r := newReceiver(t)
		s = newWebhookServer(webhooksTo(r, WithWebhookStore(fs)), WithLogger(slog.New(slog.DiscardHandler)))
		mustSubscribe(t, s, "alice", subscribeTo(r, nil))
		return func() { _, rpcErr = call(t, s.handler, "alice", "events/unsubscribe", subscribeTo(r, nil)) }
	}
	ops := opsOf(t, setup)
	for k := 1; k <= ops; k++ {
		synctest.Test(t, func(t *testing.T) {
			fs := newFaultyStore()
			step := setup(t, fs)
			fs.arm(k)
			step()
			if rpcErr == nil || rpcErr.Code != jsonrpc.CodeInternalError {
				t.Fatalf("failing store operation %d of %d: error = %v", k, ops, rpcErr)
			}
		})
	}
}

func TestAStoreFailureDuringDeliveryLosesNoEvent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T, s *webhookServer)
	}{
		{"events", func(t *testing.T, _ *webhookServer) { t.Helper() }},
		{"a gap", func(t *testing.T, s *webhookServer) {
			t.Helper()
			s.emit(t, "lost", "lost", "lost")
		}},
		{"a subscription whose record is gone", func(t *testing.T, s *webhookServer) {
			t.Helper()
			_, _ = s.x.webhooks.store.Delete(context.Background(), collection, subscriptionKey(aliceID()))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var r *receiver
			var s *webhookServer
			var passErr error
			setup := func(t *testing.T, fs *faultyStore) func() {
				t.Helper()
				t.Helper()
				r = newReceiver(t)
				s = newWebhookServer(webhooksTo(r, WithWebhookStore(fs)), WithLog(NewMemoryLog(3)), WithLogger(slog.New(slog.DiscardHandler)))
				mustSubscribe(t, s, "alice", subscribeTo(r, nil))
				c.setup(t, s)
				s.emit(t, "api", "web")
				return func() { passErr = s.x.DeliverWebhooks(context.Background()) }
			}
			ops := opsOf(t, setup)
			want := firsts(r.kinds())
			for k := 1; k <= ops; k++ {
				synctest.Test(t, func(t *testing.T) {
					fs := newFaultyStore()
					step := setup(t, fs)
					fs.arm(k)
					step()
					time.Sleep(time.Minute)
					deliver(t, s)
					if got := firsts(r.kinds()); !slices.Equal(got, want) || passErr != nil && k != 1 {
						t.Fatalf("failing store operation %d of %d: delivered %v, want %v; pass error %v", k, ops, got, want, passErr)
					}
				})
			}
		})
	}
}

// firsts returns kinds without repeats: an event resent after a store
// failure counts once, where it first arrived.
func firsts(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

func TestAnIndexEntryRacingWritersDropIsLoggedAndLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fs := newFaultyStore()
		fs.dropPrefix = "index-"
		var logs bytes.Buffer
		x := New(WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		w := NewWebhooks(WithWebhookStore(fs))
		if err := w.addToIndex(context.Background(), x, "index-build", "sub_1", timestamp(now().Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), "could not add a webhook subscription to an index") {
			t.Fatalf("logs = %s", logs.String())
		}
	})
}

func TestAddingToAnIndexStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		w := NewWebhooks()
		if err := w.addToIndex(ctx, New(), "index-build", "sub_1", timestamp(now().Add(time.Hour))); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRemovingAnAbsentIndexEntryWritesNothing(t *testing.T) {
	t.Parallel()
	fs := newFaultyStore()
	w := NewWebhooks(WithWebhookStore(fs))
	if err := w.removeFromIndex(context.Background(), "index-build", "sub_1"); err != nil || fs.now() != 1 {
		t.Fatalf("err = %v after %d operations", err, fs.now())
	}
}

func TestTheSenderLogsAFailedPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fs := newFaultyStore()
		var logs bytes.Buffer
		x := New(WithWebhooks(NewWebhooks(WithWebhookStore(fs), WithSendInterval(time.Second))), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		Define[build](x, "build")
		fs.arm(1)
		if err := x.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := x.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), "a webhook delivery pass failed") {
			t.Fatalf("logs = %s", logs.String())
		}
	})
}

func TestWritePythonStringEscapesAsJSONDumps(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	writePythonString(&buf, "a\r\"\u00e9\x00\U0001F600")
	if got := buf.String(); got != `"a\r\"\u00e9\u0000\ud83d\ude00"` {
		t.Fatalf("got %s", got)
	}
}
