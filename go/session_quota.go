package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/prefectlabs/fastmcp-go/store"
)

// The index is separate from the state Python FastMCP reads.
const sessionIndexCollection = "fastmcp_session_index"

type sessionQuota struct {
	mu    *sync.Mutex
	key   string
	id    string
	limit int
}

type sessionIndex struct {
	IDs []string `json:"ids"`
}

// Keep the reservation live throughout the write. Even the first state
// write can take long enough for a timer started at admission to expire.
func (q *sessionQuota) write(ctx context.Context, session *SessionState, raw json.RawMessage) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	index, err := q.reserve(ctx, session)
	if err != nil {
		return err
	}
	err = session.write(ctx, raw)
	if session.ttl != store.NoExpiry {
		// A replica may have reused the slot during the state write.
		// Leave its new index alone. Failure here leaves a bounded
		// reservation for the next writer to trim and expire.
		current, _, readErr := session.store.Get(ctx, sessionIndexCollection, q.key)
		if readErr == nil && bytes.Equal(current, index) {
			_ = session.store.Put(ctx, sessionIndexCollection, q.key, index, session.ttl)
		}
	}
	return err
}

func (q *sessionQuota) reserve(ctx context.Context, session *SessionState) (json.RawMessage, error) {
	raw, found, err := session.store.Get(ctx, sessionIndexCollection, q.key)
	if err != nil {
		return nil, err
	}
	var index sessionIndex
	// An unreadable index can still represent live sessions. Treating it
	// as empty would grant the caller a second set of slots.
	if found && (json.Unmarshal(raw, &index) != nil || index.IDs == nil || slices.Contains(index.IDs, "")) {
		return nil, errors.New("fastmcp: invalid session index")
	}
	if !slices.Contains(index.IDs, q.id) {
		if err := q.admit(ctx, session, &index); err != nil {
			return nil, err
		}
	}
	raw = mustJSON(index)
	return raw, session.store.Put(ctx, sessionIndexCollection, q.key, raw, store.NoExpiry)
}

func (q *sessionQuota) admit(ctx context.Context, session *SessionState, index *sessionIndex) error {
	// An older replica may have let the index expire while this session
	// was still live. Check a resolved handle before charging it again.
	if session.id != "" {
		exists, err := session.exists(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return ErrInvalidSession
		}
	}
	if len(index.IDs) >= q.limit {
		live := index.IDs[:0]
		for _, id := range index.IDs {
			existing := SessionState{store: session.store, key: sessionKeyForSegment(q.key, id)}
			exists, err := existing.exists(ctx)
			if err != nil {
				return err
			}
			if exists {
				live = append(live, id)
			}
		}
		if len(live) >= q.limit {
			return &Error{err: fmt.Errorf("fastmcp: the caller has %d sessions, the most the server allows "+
				"(see WithMaxCallerSessions); end one with end_session first", len(live))}
		}
		index.IDs = live
	}
	index.IDs = append(index.IDs, q.id)
	return nil
}
