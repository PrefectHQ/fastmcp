package oauth

import (
	"container/heap"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// Limits of the in-memory replay cache. An honest client presents one
// assertion per token request, and each is remembered for at most 330
// seconds, its lifetime and the clock skew.
const (
	cimdMaxJTIs          = 100000
	cimdMaxJTIsPerClient = 1000
)

// A replayCache remembers the jti of each private_key_jwt assertion it
// accepted until the assertion expires, so the same assertion is not
// accepted twice. It is safe for concurrent use.
//
// With a store, the jtis are kept there, so servers that share the store
// share them. A store has no atomic insert, so two servers that receive
// the same assertion at the same moment can both accept it; one that
// receives it later refuses it.
//
// Without a store, each client may have maxPerClient jtis remembered, so
// one client cannot use up another's room; past that, its assertions are
// refused until older ones expire. When the cache as a whole is full, it
// forgets the jti that expires first, so a flood of clients cannot lock
// every other client out. That jti's assertion could then be replayed
// until it expires, which is the cost of refusing no one.
type replayCache struct {
	store             store.Collection[float64]
	hasStore          bool
	max, maxPerClient int
	logger            *slog.Logger

	mu        sync.Mutex
	until     map[replayKey]float64
	perClient map[string]int
	expiries  expiryHeap
}

type replayKey struct{ client, jti string }

func newReplayCache(s store.Store, logger *slog.Logger) *replayCache {
	c := &replayCache{
		max:          cimdMaxJTIs,
		maxPerClient: cimdMaxJTIsPerClient,
		logger:       logger,
		until:        map[replayKey]float64{},
		perClient:    map[string]int{},
	}
	if s != nil {
		c.store, c.hasStore = store.NewCollection[float64](s, "oauth-cimd-jtis"), true
	}
	return c
}

// remember records a client's jti until, a Unix time, and refuses one
// already recorded with a [*ClientAssertionError]. A store's failure
// returns its error, which is not a refusal.
func (c *replayCache) remember(ctx context.Context, clientID, jti string, until, now float64) error {
	if c.hasStore {
		return c.rememberInStore(ctx, clientID, jti, until, now)
	}
	key := replayKey{clientID, jti}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetExpiredLocked(now)
	if _, seen := c.until[key]; seen {
		return refuseAssertion("Assertion replay detected: jti %s already used", jti)
	}
	if c.perClient[clientID] >= c.maxPerClient {
		c.logger.Warn("JTI cache full for a client, possible attack", "client_id", clientID, "max", c.maxPerClient)
		return refuseAssertion("Server overloaded, please retry")
	}
	if len(c.until) >= c.max {
		c.logger.Warn("JTI cache at max capacity, possible attack; forgetting the assertion that expires first", "max", c.max)
		first, _ := heap.Pop(&c.expiries).(expiry)
		c.forgetLocked(first.key)
	}
	c.until[key] = until
	c.perClient[clientID]++
	heap.Push(&c.expiries, expiry{until, key})
	return nil
}

// rememberInStore checks and records the jti in the store, under its hash
// so a long jti does not make a long key.
func (c *replayCache) rememberInStore(ctx context.Context, clientID, jti string, until, now float64) error {
	key := hashed(clientID + "\x00" + jti)
	_, seen, err := c.store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("oauth: checking an assertion's jti: %w", err)
	}
	if seen {
		return refuseAssertion("Assertion replay detected: jti %s already used", jti)
	}
	// A TTL of zero would keep the jti forever, so it is at least a second.
	ttl := max(time.Duration((until-now)*float64(time.Second)), time.Second)
	if err := c.store.Put(ctx, key, until, ttl); err != nil {
		return fmt.Errorf("oauth: recording an assertion's jti: %w", err)
	}
	return nil
}

// forgetExpiredLocked forgets the jtis whose assertions expired by now.
func (c *replayCache) forgetExpiredLocked(now float64) {
	for len(c.expiries) > 0 && c.expiries[0].until <= now {
		first, _ := heap.Pop(&c.expiries).(expiry)
		c.forgetLocked(first.key)
	}
}

func (c *replayCache) forgetLocked(key replayKey) {
	delete(c.until, key)
	if c.perClient[key.client]--; c.perClient[key.client] == 0 {
		delete(c.perClient, key.client)
	}
}

// expiryHeap orders remembered jtis by when they expire, soonest first.
type expiryHeap []expiry

type expiry struct {
	until float64
	key   replayKey
}

func (h expiryHeap) Len() int           { return len(h) }
func (h expiryHeap) Less(i, j int) bool { return h[i].until < h[j].until }
func (h expiryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *expiryHeap) Push(x any) {
	e, _ := x.(expiry)
	*h = append(*h, e)
}

func (h *expiryHeap) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}
