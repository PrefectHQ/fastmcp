package fastmcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// ownerOf returns the server whose component the request in ctx is
// running: the server whose middleware chain the request is in, which for
// a component of a mounted server is the mounted server, or else the
// server of the request. Session state and per-caller rules live in that
// server's store.
func ownerOf(ctx context.Context) (*Server, error) {
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		return state.server, nil
	}
	if r, ok := requestFrom(ctx); ok && r.server != nil {
		return r.server, nil
	}
	return nil, ErrNoRequest
}

// sessionOf returns the session id, in s's store, of the caller of the
// request in ctx, which CreateSession made and so expires.
func (s *Server) sessionOf(ctx context.Context, id string) *SessionState {
	principal, ok := principalOf(ctx)
	return &SessionState{
		store: s.sessionStore(), key: sessionKey(principal, ok, id),
		ttl: s.sessions.sessionTTL(), maxSize: s.sessions.maxSessionSize(),
	}
}

// UserSession returns the session of the caller of the request in ctx,
// keyed by its access token's client ID, issuer, and subject, as Python
// FastMCP injects a UserSession parameter. It needs no [CreateSession]:
// each caller has one. Its ID is "".
//
// UserSession returns [ErrSessionAuth] for a request without an access
// token, and [ErrNoRequest] outside a request.
func UserSession(ctx context.Context) (*SessionState, error) {
	s, err := ownerOf(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := AccessToken(ctx); !ok {
		return nil, ErrSessionAuth
	}
	session := s.sessionOf(ctx, userSessionID)
	session.ttl = store.NoExpiry
	return session, nil
}

// GetSession returns the session id names, as Python FastMCP's
// get_session does. The session is the caller's, keyed by its access
// token's client ID, issuer, and subject, so one caller cannot reach
// another's session whatever ID it passes. Without an access token every
// caller is the same one, and an ID is a bearer handle: whoever holds it
// can use the session.
//
// GetSession returns [ErrInvalidSession] when the caller did not create a
// session with that ID through [CreateSession], or ended it, and
// [ErrNoRequest] outside a request.
func GetSession(ctx context.Context, id SessionID) (*SessionState, error) {
	s, err := ownerOf(ctx)
	if err != nil {
		return nil, err
	}
	session := s.sessionOf(ctx, string(id))
	session.id = id
	exists, err := session.exists(ctx)
	if err != nil {
		return nil, err
	}
	if !exists {
		// The reason stays out of the error, which reaches the caller.
		s.logger().Debug("fastmcp: rejected a session ID that has no session for the caller", "session_id", string(id))
		return nil, ErrInvalidSession
	}
	return session, nil
}

// CreateSession makes a session for the caller of the request in ctx and
// returns its ID, a random UUID, which [GetSession] resolves on later
// requests. Python FastMCP's create_session, which the tool of the same
// name from [SessionProvider] calls. It returns [ErrNoRequest] outside a
// request.
func CreateSession(ctx context.Context) (SessionID, error) {
	s, err := ownerOf(ctx)
	if err != nil {
		return "", err
	}
	id := newUUID()
	if limit := s.sessions.maxCallerSessions(); limit > 0 {
		if err := s.admitSession(ctx, id, limit); err != nil {
			return "", err
		}
	}
	if err := s.sessionOf(ctx, id).create(ctx, time.Now()); err != nil {
		return "", err
	}
	return SessionID(id), nil
}

// sessionIndexCollection is the store collection of each caller's index
// of the sessions CreateSession made for it: a Go record that Python
// FastMCP does not read, so it is kept apart from Python's state.
const sessionIndexCollection = "fastmcp_session_index"

// admitSession records id in the index of the caller's sessions, unless
// the caller has limit live sessions. The index lists every session made
// since it was last trimmed; a full one is trimmed to the sessions that
// still exist, which leaves out those that ended or expired.
func (s *Server) admitSession(ctx context.Context, id string, limit int) error {
	principal, ok := principalOf(ctx)
	key := principalSegment(principal, ok)
	st := s.sessionStore()
	s.sessions.indexMu.Lock()
	defer s.sessions.indexMu.Unlock()
	raw, _, err := st.Get(ctx, sessionIndexCollection, key)
	if err != nil {
		return err
	}
	var index struct {
		IDs []string `json:"ids"`
	}
	// An index that does not decode counts nothing.
	_ = json.Unmarshal(raw, &index)
	if len(index.IDs) >= limit {
		live := []string{}
		for _, existing := range index.IDs {
			exists, err := s.sessionOf(ctx, existing).exists(ctx)
			if err != nil {
				return err
			}
			if exists {
				live = append(live, existing)
			}
		}
		if index.IDs = live; len(live) >= limit {
			return &Error{err: fmt.Errorf("fastmcp: the caller has %d sessions, the most the server allows "+
				"(see WithMaxCallerSessions); end one with end_session first", len(live))}
		}
	}
	index.IDs = append(index.IDs, id)
	return st.Put(ctx, sessionIndexCollection, key, mustJSON(index), s.sessions.sessionTTL())
}

// EndSession deletes the caller's session id and its state, so the ID no
// longer resolves. Python FastMCP's end_session, which the tool of the
// same name from [SessionProvider] calls. It returns what [GetSession]
// returns for an ID that does not resolve.
func EndSession(ctx context.Context, id SessionID) error {
	session, err := GetSession(ctx, id)
	if err != nil {
		return err
	}
	return session.End(ctx)
}

// newUUID returns a random version 4 UUID, as Python's str(uuid4())
// writes it.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails.
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
