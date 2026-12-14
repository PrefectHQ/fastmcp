package fastmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/schema"
	"github.com/prefectlabs/fastmcp-go/store"
)

// SessionID is a tool argument that names a session [CreateSession]
// made, as Python FastMCP's SessionId does. Its property in a tool's input
// schema is a required string whose description is
// [SessionIDDescription], after any description the field's jsonschema
// tag gives, so a model learns from the schema alone to create a session
// and pass its ID back. Resolve it with [GetSession].
type SessionID string

// SessionIDDescription is the description a [SessionID] property gets in
// a tool's input schema, word for word as Python FastMCP writes it. It
// names no tool, because a mounted server's create_session tool may be
// served under another name.
const SessionIDDescription = "Session identifier. Use a tool to create a session, then pass the resulting " +
	"id here to persist state across calls in the same session."

// ErrSessionAuth is the error [UserSession] returns for a request without
// an access token, which has no caller to key a session on. It is an
// [*Error], so the caller sees its message even when the server masks
// error details, as Python FastMCP sends its SessionAuthError.
var ErrSessionAuth error = &Error{err: sessionError("fastmcp.UserSession requires an authenticated principal, " +
	"but this request is unauthenticated. Use a fastmcp.SessionID argument for cross-call state " +
	"on unauthenticated connections.")}

// ErrInvalidSession is the error [GetSession] and [EndSession] return for
// an ID that does not name a session the caller created. A write to a
// session that ended or expired also returns this error. The message,
// Python FastMCP's, is the same whether no session has the ID or another
// caller's does, so a caller cannot probe for other callers' sessions. It
// is an [*Error], so the caller sees its message even when the server
// masks error details, as Python FastMCP sends its InvalidSession.
var ErrInvalidSession error = &Error{err: sessionError("Invalid or unknown session.")}

func init() { schema.DescribeType(reflect.TypeFor[SessionID](), SessionIDDescription) }

// sessionError is an error whose message is the one Python FastMCP sends,
// which starts with a capital letter and ends with a period.
type sessionError string

func (e sessionError) Error() string { return string(e) }

// stateCollection is the store collection that Python FastMCP keeps
// session state and per-caller visibility rules in.
const stateCollection = "fastmcp_state"

// The keys of a session's stored object: user state lives under
// stateField, and createdField marks a session CreateSession made, so a
// created session that holds nothing differs from one that never existed,
// and Clear cannot remove the mark.
const (
	stateField   = "state"
	createdField = "_created"
)

// userSessionID is the ID part of the key of a caller's UserSession. The
// caller is already hashed into the key, and the ID CreateSession makes is
// a UUID, so the two never collide.
const userSessionID = "_user"

// A SessionState is one bucket of state kept in the server's session store
// across requests, as Python FastMCP's Session is: a caller's own, from
// [UserSession], or one a caller created, from [GetSession]. Values are
// JSON. The bucket is stored as one object under one key, so two requests
// that change one session at once can lose one change, as in Python;
// session state is small and one agent usually drives it one call at a
// time.
//
// A session holds at most the state [WithMaxSessionSize] allows. One that
// [CreateSession] made expires after the time [WithSessionTTL] sets,
// counted from when it was made or last changed; a [UserSession] does not
// expire. A write cannot recreate a session after [EndSession] or expiry.
type SessionState struct {
	store store.Store
	key   string
	id    SessionID
	quota *sessionQuota
	// ttl is the time to live of each write, and maxSize the most bytes
	// the stored object may take, or 0 for no limit.
	ttl     time.Duration
	maxSize int
}

// sessionKey returns the store key of the session id of principal, as
// Python FastMCP's session_storage_key writes it: "session:", the hex
// SHA-256 of the principal, or "anon" for a caller without a token, ":",
// and the ID. Hashing keeps the caller's identity out of the key and a ":"
// in it from splitting the key.
func sessionKey(principal string, hasPrincipal bool, id string) string {
	return sessionKeyForSegment(principalSegment(principal, hasPrincipal), id)
}

func sessionKeyForSegment(segment, id string) string {
	return "session:" + segment + ":" + id
}

// principalSegment returns the hex SHA-256 of principal, or "anon".
func principalSegment(principal string, hasPrincipal bool) string {
	if !hasPrincipal {
		return "anon"
	}
	sum := sha256.Sum256([]byte(principal))
	return hex.EncodeToString(sum[:])
}

// ID returns the ID of a session from [GetSession] or [CreateSession],
// and "" for a [UserSession], whose bucket is the caller and has no ID.
func (s *SessionState) ID() SessionID { return s.id }

// load returns the session's stored object, or nil when there is none.
func (s *SessionState) load(ctx context.Context) (map[string]json.RawMessage, error) {
	raw, ok, err := s.store.Get(ctx, stateCollection, s.key)
	if err != nil || !ok {
		return nil, err
	}
	var wrapped struct {
		Value map[string]json.RawMessage `json:"value"`
	}
	// A value that is not a session's object reads as no session, as
	// Python's Session reads a stored value that is not a dict.
	_ = json.Unmarshal(raw, &wrapped)
	return wrapped.Value, nil
}

// save stores the session's object as Python FastMCP's StateValue, for
// the session's time to live from now, unless it takes more bytes than
// the session may.
func (s *SessionState) save(ctx context.Context, object map[string]json.RawMessage) error {
	raw := mustJSON(map[string]any{"value": object})
	if s.maxSize > 0 && len(raw) > s.maxSize {
		return fmt.Errorf("fastmcp: the session's state would take %d bytes, more than the %d the server allows (see WithMaxSessionSize)", len(raw), s.maxSize)
	}
	if s.quota != nil {
		return s.quota.write(ctx, s, raw)
	}
	return s.write(ctx, raw)
}

func (s *SessionState) write(ctx context.Context, raw json.RawMessage) error {
	// Only GetSession sets id. Creation and the implicit user bucket
	// can write new keys. A resolved handle must never recreate one
	// that expired or was deleted after the read.
	if s.id == "" {
		return s.store.Put(ctx, stateCollection, s.key, raw, s.ttl)
	}
	stored, err := s.store.PutIfPresent(ctx, stateCollection, s.key, raw, s.ttl)
	if err == nil && !stored {
		return ErrInvalidSession
	}
	return err
}

// state returns the user state in a stored object, empty when it has
// none or it is not an object.
func state(object map[string]json.RawMessage) map[string]json.RawMessage {
	var values map[string]json.RawMessage
	if json.Unmarshal(object[stateField], &values) != nil || values == nil {
		return map[string]json.RawMessage{}
	}
	return values
}

// Get returns the JSON stored under key, and reports false when nothing
// is. [SessionValue] decodes it into a Go type.
func (s *SessionState) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	object, err := s.load(ctx)
	if err != nil {
		return nil, false, err
	}
	value, ok := state(object)[key]
	return value, ok, nil
}

// SessionValue returns the value stored under key in session, decoded
// into T, and reports false when nothing is. It returns an error when the
// store fails or the value does not decode into T.
func SessionValue[T any](ctx context.Context, session *SessionState, key string) (T, bool, error) {
	var v T
	raw, ok, err := session.Get(ctx, key)
	if err != nil || !ok {
		return v, false, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, false, fmt.Errorf("fastmcp: session value %q: %w", key, err)
	}
	return v, true, nil
}

// Set stores value, encoded as JSON, under key. It returns an error when
// value does not encode or the store fails.
func (s *SessionState) Set(ctx context.Context, key string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("fastmcp: session value %q: %w", key, err)
	}
	object, err := s.load(ctx)
	if err != nil {
		return err
	}
	if object == nil {
		object = map[string]json.RawMessage{}
	}
	values := state(object)
	values[key] = encoded
	object[stateField] = mustJSON(values)
	return s.save(ctx, object)
}

// Delete removes key from the session. A key that is not set is not an
// error.
func (s *SessionState) Delete(ctx context.Context, key string) error {
	object, err := s.load(ctx)
	if err != nil || object == nil {
		return err
	}
	values := state(object)
	if _, ok := values[key]; !ok {
		return nil
	}
	delete(values, key)
	object[stateField] = mustJSON(values)
	return s.save(ctx, object)
}

// Clear removes every value from the session and keeps the session, so
// its ID still resolves. [SessionState.End] removes the session itself.
func (s *SessionState) Clear(ctx context.Context) error {
	object, err := s.load(ctx)
	if err != nil || object == nil {
		return err
	}
	object[stateField] = json.RawMessage(`{}`)
	return s.save(ctx, object)
}

// End deletes the session and its state, so its ID no longer resolves.
// The create_session tool's partner, end_session, calls it.
func (s *SessionState) End(ctx context.Context) error {
	_, err := s.store.Delete(ctx, stateCollection, s.key)
	return err
}

// exists reports whether CreateSession made the session.
func (s *SessionState) exists(ctx context.Context) (bool, error) {
	object, err := s.load(ctx)
	_, created := object[createdField]
	return created, err
}

// create marks the session as made, keeping anything already stored.
func (s *SessionState) create(ctx context.Context, now time.Time) error {
	object, err := s.load(ctx)
	if err != nil {
		return err
	}
	if object == nil {
		object = map[string]json.RawMessage{}
	}
	// Python writes time.time(), seconds since the epoch as a float.
	object[createdField] = mustJSON(float64(now.UnixMicro()) / 1e6)
	if _, ok := object[stateField]; !ok {
		object[stateField] = json.RawMessage(`{}`)
	}
	return s.save(ctx, object)
}

// mustJSON encodes a value that always encodes: one built of strings,
// numbers, records, and JSON this package encoded or a store returned.
func mustJSON(v any) json.RawMessage {
	return must.Value(json.Marshal(v))
}

// sessionStore is the store a server keeps session state and per-caller
// visibility rules in: the one [WithSessionStore] gave, or a memory store
// made on first use.
type sessionStore struct {
	once  sync.Once
	store store.Store
	// rulesMu serializes changes to per-caller visibility rules, which
	// read the rules, change them, and write them back.
	rulesMu sync.Mutex
	// The limits the options set, or nil for the defaults.
	ttl                         *time.Duration
	maxSize, maxRules, maxCount *int
	// indexMu serializes changes to callers' session indexes.
	indexMu sync.Mutex
}

// The default limits on sessions: a session that CreateSession made
// expires a day after it last changed, as a caller's visibility rules do;
// a session holds a mebibyte; a caller has 100 live sessions and 256
// visibility rules.
const (
	defaultSessionTTL        = 24 * time.Hour
	defaultMaxSessionSize    = 1 << 20
	defaultMaxCallerSessions = 100
	defaultMaxCallerRules    = 256
)

// sessionTTL returns the time to live of a session CreateSession made.
func (s *sessionStore) sessionTTL() time.Duration {
	ttl := orDefault(s.ttl, defaultSessionTTL)
	if ttl <= 0 {
		return store.NoExpiry
	}
	return ttl
}

// maxSessionSize returns the most bytes one session takes, or 0 or less
// for no limit.
func (s *sessionStore) maxSessionSize() int { return orDefault(s.maxSize, defaultMaxSessionSize) }

// maxCallerSessions returns the most live sessions one caller has, or 0
// or less for no limit.
func (s *sessionStore) maxCallerSessions() int {
	return orDefault(s.maxCount, defaultMaxCallerSessions)
}

// maxCallerRules returns the most visibility rules one caller has, or 0
// or less for no limit.
func (s *sessionStore) maxCallerRules() int { return orDefault(s.maxRules, defaultMaxCallerRules) }

// orDefault returns what p points to, or def when p is nil.
func orDefault[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// sessionStore returns the server's session store.
func (s *Server) sessionStore() store.Store {
	s.sessions.once.Do(func() {
		if s.sessions.store == nil {
			s.sessions.store = store.NewMemory()
		}
	})
	return s.sessions.store
}

// WithSessionStore keeps the server's session state and per-caller
// visibility rules in st, in the collection "fastmcp_state" and the keys
// and layout Python FastMCP uses, so servers that share st, Go or Python,
// share sessions. Python FastMCP's session_state_store. The default is a
// memory store of the server's own.
//
// A session that [CreateSession] made expires after the time
// [WithSessionTTL] sets, and a [UserSession] does not expire. Per-caller
// visibility rules expire a day after they last changed, as in Python.
func WithSessionStore(st store.Store) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) { s.sessions.store = st })
	}
}

// WithSessionTTL sets how long a session that [CreateSession] or the
// create_session tool made lasts after it was made or last changed;
// reading it does not extend it. Zero or less means sessions last until
// [EndSession] or the store removes them, as in Python FastMCP. The
// default is 24 hours. A [UserSession] does not expire.
func WithSessionTTL(ttl time.Duration) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) { s.sessions.ttl = &ttl })
	}
}

// WithMaxSessionSize sets the most bytes one session's stored state may
// take, so a caller cannot make the store hold without limit; a change
// that would store more fails. Zero or less means no limit, as in Python
// FastMCP. The default is 1 MiB.
func WithMaxSessionSize(n int) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) { s.sessions.maxSize = &n })
	}
}

// WithMaxCallerSessions sets the most live sessions, those that
// [CreateSession] made and that have neither ended nor expired, one
// caller may have, so one caller cannot hold the size [WithMaxSessionSize]
// allows many times over; a session past it fails. Callers without a
// token are one caller. Zero or less means no limit, as in Python
// FastMCP. The default is 100.
//
// The server counts the sessions it made in the session store, so
// servers sharing a store share the count. Use the same lifetime and
// limit on every server. Concurrent writes across servers can make the
// count approximate.
func WithMaxCallerSessions(n int) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) { s.sessions.maxCount = &n })
	}
}

// WithMaxCallerRules sets the most visibility rules one caller may have
// (see [EnableComponents]), since every request the caller makes reads
// them all; a rule past it fails. A rule identical to one the caller has
// replaces it and does not count again, as does one that differs only in
// the order of a list or a repeat in one. A tool that disables components
// as a lock must check the error, since a caller with all the rules it
// may have cannot add one; [ResetVisibility] clears them. Zero or less
// means no limit, as in Python FastMCP. The default is 256.
func WithMaxCallerRules(n int) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) { s.sessions.maxRules = &n })
	}
}
