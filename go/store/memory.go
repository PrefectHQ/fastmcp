package store

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"
)

// Memory is a [Store] that keeps entries in a map, for one process. It is
// the store FastMCP uses when none is configured, and what tests use. Its
// entries are lost when the process exits, and replicas of a server do not
// share them.
type Memory struct {
	mu      sync.Mutex
	entries map[compoundKey]Entry
	// sweepAt is the map size at which the next Put sweeps out expired
	// entries. Expired entries that nobody reads again would otherwise
	// stay in the map forever. Each sweep sets it to twice the size it
	// leaves, so the cost of a put stays constant on average.
	sweepAt int
}

type compoundKey struct{ collection, key string }

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{entries: map[compoundKey]Entry{}}
}

// Get returns the value under collection and key, and false when there is
// none or it has expired.
func (m *Memory) Get(_ context.Context, collection, key string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.live(compoundKey{collection, key})
	if !ok {
		return nil, false, nil
	}
	return bytes.Clone(e.Value), true, nil
}

// Put stores value under collection and key.
func (m *Memory) Put(_ context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	e, err := NewEntry(value, ttl)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) >= m.sweepAt {
		m.sweep()
	}
	m.entries[compoundKey{collection, key}] = e
	return nil
}

// PutIfAbsent stores value under collection and key unless a value that
// has not expired is there.
func (m *Memory) PutIfAbsent(_ context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	return m.putIf(collection, key, value, ttl, false)
}

// PutIfPresent replaces the entry under collection and key only while it is live.
func (m *Memory) PutIfPresent(_ context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	return m.putIf(collection, key, value, ttl, true)
}

func (m *Memory) putIf(collection, key string, value json.RawMessage, ttl time.Duration, present bool) (bool, error) {
	e, err := NewEntry(value, ttl)
	if err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := compoundKey{collection, key}
	if _, ok := m.live(k); ok != present {
		return false, nil
	}
	m.entries[k] = e
	return true, nil
}

// Delete removes the value under collection and key, and reports whether
// this call removed it. An expired value counts as already gone.
func (m *Memory) Delete(_ context.Context, collection, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := compoundKey{collection, key}
	_, ok := m.live(k)
	delete(m.entries, k)
	return ok, nil
}

// live returns the entry under k unless it has expired, and drops it from
// the map when it has. The caller holds m.mu.
func (m *Memory) live(k compoundKey) (Entry, bool) {
	e, ok := m.entries[k]
	if ok && e.Expired(time.Now()) {
		delete(m.entries, k)
		return Entry{}, false
	}
	return e, ok
}

// sweep drops every expired entry. The caller holds m.mu.
func (m *Memory) sweep() {
	now := time.Now()
	for k, e := range m.entries {
		if e.Expired(now) {
			delete(m.entries, k)
		}
	}
	m.sweepAt = 2 * len(m.entries)
}
