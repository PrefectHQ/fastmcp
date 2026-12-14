// Package redis stores key-value entries and event logs in Redis. [Store]
// and [EventLog] use the same keys and records as Python FastMCP.
//
// A [Store] keeps each entry under the Redis key "<collection>::<key>", as
// a JSON string in the document format [store.Entry] reads and writes,
// with the collection and key included. An entry with a time to live is
// written with SET ... EX, with the seconds py-key-value computes: the
// whole seconds left until the document's expiry time, at least one. Get
// and Delete go by the document's expiry time, so an entry that Redis keeps
// a little past it, after the floor of one second, is still expired.
//
// It is a separate module, so that programs that do not use it do not
// require a Redis client.
package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/store"
)

// Store is a [store.Store] in a Redis database. Replicas of a server that
// share the database share its entries, and Delete is one GETDEL, so when
// several replicas delete a key at once at most one sees true, and only for
// an entry that had not expired. GETDEL needs Redis 6.2 or later.
type Store struct {
	client goredis.UniversalClient
}

var _ store.Store = (*Store)(nil)

// New returns a store in the database client connects to. The caller
// owns client and closes it. A client for a URL such as
// redis://localhost:6379/0 comes from
//
//	opts, err := redis.ParseURL(url)
//	client := redis.NewClient(opts)
//
// in package github.com/redis/go-redis/v9.
func New(client goredis.UniversalClient) *Store {
	return &Store{client: client}
}

// redisKey is py-key-value's compound key.
func redisKey(collection, key string) string {
	return collection + "::" + key
}

// Get returns the value under collection and key, and false when there is
// none or it has expired. A Redis value that is not an entry document
// reads as missing, as it does in Python.
func (s *Store) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	data, err := s.client.Get(ctx, redisKey(collection, key)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("store/redis: %w", err)
	}
	e, live := liveEntry(data)
	return e.Value, live, nil
}

// liveEntry parses data as an entry document, and reports whether it is
// one that has not expired.
func liveEntry(data []byte) (store.Entry, bool) {
	var e store.Entry
	if json.Unmarshal(data, &e) != nil || e.Expired(time.Now()) {
		return store.Entry{}, false
	}
	return e, true
}

// Put sets the Redis key for collection and key to the entry document,
// with an expiry unless ttl is [store.NoExpiry].
func (s *Store) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	doc, expiry, err := document(collection, key, value, ttl)
	if err != nil {
		return err
	}
	if err := s.client.Set(ctx, redisKey(collection, key), doc, expiry).Err(); err != nil {
		return fmt.Errorf("store/redis: %w", err)
	}
	return nil
}

// document returns the entry document for value and the Redis expiry to
// set it with. go-redis sends a zero expiration as a SET with no expiry.
// py-key-value measures the time left after it builds the entry and
// truncates it to whole seconds, with a floor of one, so a TTL of a
// minute is usually written as EX 59.
func document(collection, key string, value json.RawMessage, ttl time.Duration) ([]byte, time.Duration, error) {
	e, err := store.NewEntry(value, ttl)
	if err != nil {
		return nil, 0, err
	}
	e.Collection, e.Key = collection, key
	doc, _ := json.Marshal(e) // An Entry from NewEntry always encodes.
	var expiry time.Duration
	if !e.ExpiresAt.IsZero() {
		expiry = max(time.Until(e.ExpiresAt).Truncate(time.Second), time.Second)
	}
	return doc, expiry, nil
}

// PutIfAbsent sets the Redis key for collection and key unless it holds an
// entry that has not expired. It reads the key under WATCH and sets it in
// MULTI, so the set fails when another client wrote the key in between,
// and then reads again: another write committed, so the key now most
// likely holds a live entry and the next read returns. It goes by the document's expiry time, as Get
// does, not by whether Redis still holds the key.
func (s *Store) PutIfAbsent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	return s.putIf(ctx, collection, key, value, ttl, false)
}

// PutIfPresent replaces a live entry under WATCH so that a concurrent
// Delete or expiry wins over a late write.
func (s *Store) PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	return s.putIf(ctx, collection, key, value, ttl, true)
}

func (s *Store) putIf(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration, present bool) (bool, error) {
	doc, expiry, err := document(collection, key, value, ttl)
	if err != nil {
		return false, err
	}
	rk := redisKey(collection, key)
	for {
		stored := false
		err := s.client.Watch(ctx, func(tx *goredis.Tx) error {
			data, err := tx.Get(ctx, rk).Bytes()
			if err != nil && !errors.Is(err, goredis.Nil) {
				return err
			}
			if _, live := liveEntry(data); live != present {
				return nil
			}
			_, err = tx.TxPipelined(ctx, func(pipe goredis.Pipeliner) error {
				return pipe.Set(ctx, rk, doc, expiry).Err()
			})
			stored = err == nil
			return err
		}, rk)
		if !errors.Is(err, goredis.TxFailedErr) {
			return stored, wrapError(err)
		}
	}
}

// wrapError prefixes err with the package name, and returns nil for nil.
func wrapError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("store/redis: %w", err)
}

// Delete removes the Redis key for collection and key, and reports whether
// this call removed an entry that had not expired. GETDEL returns the
// value to one caller only, which then checks the document's expiry time.
// Python's Redis store reports true whenever DEL removes the key, so the
// two differ for a key Redis still holds after its document has expired,
// as it does for a value set for less than a second. A value that is not
// an entry document is removed and counts as expired.
func (s *Store) Delete(ctx context.Context, collection, key string) (bool, error) {
	data, err := s.client.GetDel(ctx, redisKey(collection, key)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store/redis: %w", err)
	}
	_, live := liveEntry(data)
	return live, nil
}
