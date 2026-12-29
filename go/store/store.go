// Package store defines the key-value store that FastMCP keeps server-side
// state in, such as OAuth client registrations and tokens, and holds an
// in-memory implementation.
//
// A [Store] holds JSON objects under a collection and a key, with an
// optional time to live. It is the Go form of the py-key-value interface
// that Python FastMCP uses: Get, Put with a TTL, and a Delete that reports
// whether this call removed the key. Go also requires atomic writes
// conditioned on a key's absence or presence. Other packages hold the other
// backends: store/file keeps entries in a directory tree, store/redis
// (a separate module) keeps them in Redis, and store/encrypted wraps any
// store to encrypt each value with Fernet. store/storetest checks that an
// implementation behaves as this package describes.
package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// Store holds JSON objects under a collection and a key. Implementations
// are safe for concurrent use.
type Store interface {
	// Get returns the value stored under collection and key. It reports
	// false, with a nil error, when there is no value or it has expired.
	Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error)
	// Put stores value, which must be a JSON object, under collection and
	// key, replacing any value already there. The value expires after
	// ttl, which must be positive; [NoExpiry] keeps it until it is
	// deleted. A ttl of zero or less is [ErrInvalidTTL], so a TTL computed
	// from a deadline that has already passed fails instead of storing a
	// value that never expires.
	Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error
	// Delete removes the value under collection and key, and reports
	// whether this call removed a value that had not expired. When several
	// callers delete the same key at once, at most one of them sees true,
	// and only for a value that is still live, so a caller that sees true
	// can treat the value as consumed, such as a single-use authorization
	// code, without reading it first.
	Delete(ctx context.Context, collection, key string) (bool, error)
	// PutIfAbsent stores value as Put does, but only when there is no
	// value under collection and key that has not expired, and reports
	// whether it stored it. When several callers put the same key at
	// once, at most one of them sees true, so a caller that sees true can
	// treat the key as claimed, such as an assertion ID that must be
	// accepted once. Python's stores have no such operation.
	PutIfAbsent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error)
	// PutIfPresent stores value as Put does only if the key still holds
	// a live entry. The check and write must be atomic so that a write
	// racing with Delete cannot recreate an entry. It reports whether
	// it stored the value.
	PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error)
}

// ErrInvalidValue is returned by Put when the value is not a JSON object.
var ErrInvalidValue = errors.New("store: the value is not a JSON object")

// ErrInvalidTTL is returned by Put when the time to live is zero or
// negative.
var ErrInvalidTTL = errors.New("store: the time to live is not positive")

// NoExpiry is the time to live that keeps a value until it is deleted.
// Python passes ttl=None for the same. Its value is the longest
// time.Duration, so a TTL computed as time.Until a deadline centuries away
// also never expires.
const NoExpiry time.Duration = math.MaxInt64

// timeFormat is the form Python's datetime.isoformat writes for a UTC time
// with microseconds. Every Python version FastMCP supports parses it.
const timeFormat = "2006-01-02T15:04:05.000000-07:00"

// Entry is a stored value with the time it was stored and the time it
// expires. Its JSON form is the document py-key-value writes for each entry
// in its file and Redis stores:
//
//	{"collection": "c", "created_at": "2026-12-10T12:00:00.000000+00:00",
//	 "expires_at": "2026-12-10T13:00:00.000000+00:00", "key": "k",
//	 "value": {...}, "version": 1}
//
// Collection and Key are written only when set, and ExpiresAt only when it
// is not zero.
type Entry struct {
	Collection string
	Key        string
	Value      json.RawMessage
	CreatedAt  time.Time
	// ExpiresAt is the zero time for an entry that does not expire.
	ExpiresAt time.Time
}

// NewEntry returns an entry for value created now, which expires after ttl,
// or never when ttl is [NoExpiry]. It returns [ErrInvalidValue] when value
// is not a JSON object, and [ErrInvalidTTL] when ttl is zero or negative.
func NewEntry(value json.RawMessage, ttl time.Duration) (Entry, error) {
	if ttl <= 0 {
		return Entry{}, ErrInvalidTTL
	}
	if !isObject(value) {
		return Entry{}, ErrInvalidValue
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, value) // isObject has already parsed value.
	now := time.Now()
	e := Entry{Value: compact.Bytes(), CreatedAt: now}
	if ttl != NoExpiry {
		e.ExpiresAt = now.Add(ttl)
	}
	return e, nil
}

// isObject reports whether data is one JSON object.
func isObject(data []byte) bool {
	var v map[string]json.RawMessage
	return json.Unmarshal(data, &v) == nil && v != nil
}

// Expired reports whether the entry has expired at now.
func (e Entry) Expired(now time.Time) bool {
	return !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt)
}

// document is an Entry's JSON form. Its fields are in the order Python's
// json.dumps(sort_keys=True) writes them.
type document struct {
	Collection string          `json:"collection,omitempty"`
	CreatedAt  string          `json:"created_at,omitempty"`
	ExpiresAt  string          `json:"expires_at,omitempty"`
	Key        string          `json:"key,omitempty"`
	Value      json.RawMessage `json:"value"`
	Version    int             `json:"version"`
}

// MarshalJSON writes the entry as a py-key-value document.
func (e Entry) MarshalJSON() ([]byte, error) {
	return json.Marshal(document{
		Collection: e.Collection,
		CreatedAt:  formatTime(e.CreatedAt),
		ExpiresAt:  formatTime(e.ExpiresAt),
		Key:        e.Key,
		Value:      e.Value,
		Version:    1,
	})
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeFormat)
}

// UnmarshalJSON reads a py-key-value document. As py-key-value does, it
// also accepts a value written as a string that holds a JSON object.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var d struct {
		Collection string          `json:"collection"`
		CreatedAt  string          `json:"created_at"`
		ExpiresAt  string          `json:"expires_at"`
		Key        string          `json:"key"`
		Value      json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("store: reading an entry: %w", err)
	}
	var inner string
	if json.Unmarshal(d.Value, &inner) == nil {
		d.Value = json.RawMessage(inner)
	}
	if !isObject(d.Value) {
		return errors.New("store: reading an entry: its value is not a JSON object")
	}
	created, err := parseTime(d.CreatedAt)
	if err != nil {
		return err
	}
	expires, err := parseTime(d.ExpiresAt)
	if err != nil {
		return err
	}
	*e = Entry{Collection: d.Collection, Key: d.Key, Value: d.Value, CreatedAt: created, ExpiresAt: expires}
	return nil
}

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: reading an entry: %w", err)
	}
	return t, nil
}
