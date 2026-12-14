package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/store"
)

// inRequest returns a context whose request is served by s, as a
// handler's is, made by the caller token, or none when token is nil.
func inRequest(t *testing.T, s *Server, token *VerifiedToken) context.Context {
	t.Helper()
	return as(withRequest(t.Context(), &request{server: s}), token)
}

func TestSessionKeysArePythons(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		principal string
		has       bool
		want      string
	}{
		// hashlib.sha256(b'["app","https://a.example","alice"]').hexdigest()
		"a caller": {`["app","https://a.example","alice"]`, true, "session:d266e8abd17900b9b2d707c6241bd334cda8b432f8b97ba1696aae1f1f5fb534:id"},
		"no token": {"", false, "session:anon:id"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := sessionKey(c.principal, c.has, "id"); got != c.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}

// TestUserSessionsAreKeyedByTheWholePrincipal sets a value in alice's
// session at one issuer, then reads it as each caller.
func TestUserSessionsAreKeyedByTheWholePrincipal(t *testing.T) {
	t.Parallel()
	alice := person("app", "https://a.example", "alice")
	cases := map[string]struct {
		reader *VerifiedToken
		sees   bool
	}{
		"the same caller":                 {person("app", "https://a.example", "alice"), true},
		"the same subject at another iss": {person("app", "https://b.example", "alice"), false},
		"another subject":                 {person("app", "https://a.example", "bob"), false},
		"another client":                  {person("other", "https://a.example", "alice"), false},
		"no subject":                      {person("app", "https://a.example", ""), false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := New("shop", WithStateKey(testSecret))
			mine := must.Value(UserSession(inRequest(t, s, alice)))
			must.OK(mine.Set(t.Context(), "fact", "secret"))

			theirs := must.Value(UserSession(inRequest(t, s, c.reader)))
			_, sees, err := theirs.Get(t.Context(), "fact")

			if sees != c.sees || err != nil || theirs.ID() != "" {
				t.Fatalf("got %v, %v", sees, err)
			}
		})
	}
}

// TestASessionIDResolvesOnlyForItsCreator creates a session as alice at
// one issuer and resolves its ID as each caller.
func TestASessionIDResolvesOnlyForItsCreator(t *testing.T) {
	t.Parallel()
	alice := person("app", "https://a.example", "alice")
	cases := map[string]struct {
		reader *VerifiedToken
		want   error
	}{
		"the creator":                     {person("app", "https://a.example", "alice"), nil},
		"the same subject at another iss": {person("app", "https://b.example", "alice"), ErrInvalidSession},
		"another subject":                 {person("app", "https://a.example", "bob"), ErrInvalidSession},
		"a caller without a token":        {nil, ErrInvalidSession},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := New("shop", WithStateKey(testSecret))
			id := must.Value(CreateSession(inRequest(t, s, alice)))

			_, err := GetSession(inRequest(t, s, c.reader), id)

			if !errors.Is(err, c.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestSessionFunctionsNeedARequest(t *testing.T) {
	t.Parallel()
	ctx := as(t.Context(), person("app", "", "alice"))
	cases := map[string]func() error{
		"UserSession": func() error { _, err := UserSession(ctx); return err },
		"UserSession without a token": func() error {
			_, err := UserSession(t.Context())
			return err
		},
		"GetSession":        func() error { _, err := GetSession(ctx, "id"); return err },
		"CreateSession":     func() error { _, err := CreateSession(ctx); return err },
		"EndSession":        func() error { return EndSession(ctx, "id") },
		"EnableComponents":  func() error { return EnableComponents(ctx, Match{All: true}) },
		"DisableComponents": func() error { return DisableComponents(ctx, Match{All: true}) },
		"ResetVisibility":   func() error { return ResetVisibility(ctx) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := call(); !errors.Is(err, ErrNoRequest) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestTheSessionProviderNeedsARequest(t *testing.T) {
	t.Parallel()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "create_session"}}

	_, served, err := SessionProvider().CallTool(t.Context(), req)

	if !served || !errors.Is(err, ErrNoRequest) {
		t.Fatalf("got %v, %v", served, err)
	}
}

func TestTheSessionProviderServesOnlyItsTools(t *testing.T) {
	t.Parallel()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "other"}}

	if _, served, err := SessionProvider().CallTool(t.Context(), req); served || err != nil {
		t.Fatalf("got %v, %v", served, err)
	}
}

// faultyStore is a memory store whose operations fail once fail is set;
// failStateGet fails only reads of session state.
type faultyStore struct {
	*store.Memory
	failGet, failPut, failDelete, failStateGet bool
}

var errStore = errors.New("store down")

func (f *faultyStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if f.failGet || f.failStateGet && collection == stateCollection {
		return nil, false, errStore
	}
	return f.Memory.Get(ctx, collection, key)
}

func (f *faultyStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if f.failPut {
		return errStore
	}
	return f.Memory.Put(ctx, collection, key, value, ttl)
}

func (f *faultyStore) PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	if f.failPut {
		return false, errStore
	}
	return f.Memory.PutIfPresent(ctx, collection, key, value, ttl)
}

func (f *faultyStore) Delete(ctx context.Context, collection, key string) (bool, error) {
	if f.failDelete {
		return false, errStore
	}
	return f.Memory.Delete(ctx, collection, key)
}

// faulted returns a context for alice in a server whose session store
// fails as fault sets, after alice created a session whose ID it returns.
func faulted(t *testing.T, fault func(*faultyStore)) (context.Context, SessionID) {
	t.Helper()
	st := &faultyStore{Memory: store.NewMemory()}
	s := New("shop", WithStateKey(testSecret), WithSessionStore(st), WithLogger(slog.New(slog.DiscardHandler)))
	ctx := inRequest(t, s, person("app", "", "alice"))
	id := must.Value(CreateSession(ctx))
	fault(st)
	return ctx, id
}

func TestSessionsReportStoreFailures(t *testing.T) {
	t.Parallel()
	failGet := func(f *faultyStore) { f.failGet = true }
	failPut := func(f *faultyStore) { f.failPut = true }
	cases := map[string]struct {
		fault func(*faultyStore)
		call  func(context.Context, SessionID) error
	}{
		"create, reading":  {failGet, func(ctx context.Context, _ SessionID) error { _, err := CreateSession(ctx); return err }},
		"create, writing":  {failPut, func(ctx context.Context, _ SessionID) error { _, err := CreateSession(ctx); return err }},
		"resolve":          {failGet, func(ctx context.Context, id SessionID) error { _, err := GetSession(ctx, id); return err }},
		"end":              {func(f *faultyStore) { f.failDelete = true }, EndSession},
		"get":              {failGet, func(ctx context.Context, _ SessionID) error { return userSessionCall(ctx, getFact) }},
		"value":            {failGet, func(ctx context.Context, _ SessionID) error { return userSessionCall(ctx, valueFact) }},
		"set, reading":     {failGet, func(ctx context.Context, _ SessionID) error { return userSessionCall(ctx, setFact) }},
		"set, writing":     {failPut, func(ctx context.Context, _ SessionID) error { return userSessionCall(ctx, setFact) }},
		"set, replacing":   {failPut, func(ctx context.Context, id SessionID) error { return setFact(ctx, must.Value(GetSession(ctx, id))) }},
		"delete":           {failGet, func(ctx context.Context, _ SessionID) error { return userSessionCall(ctx, deleteFact) }},
		"clear":            {failGet, func(ctx context.Context, _ SessionID) error { return userSessionCall(ctx, clearAll) }},
		"enable, reading":  {failGet, func(ctx context.Context, _ SessionID) error { return EnableComponents(ctx, Match{All: true}) }},
		"enable, writing":  {failPut, func(ctx context.Context, _ SessionID) error { return EnableComponents(ctx, Match{All: true}) }},
		"reset, writing":   {failPut, func(ctx context.Context, _ SessionID) error { return ResetVisibility(ctx) }},
		"disable, reading": {failGet, func(ctx context.Context, _ SessionID) error { return DisableComponents(ctx, Match{All: true}) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, id := faulted(t, c.fault)

			if err := c.call(ctx, id); !errors.Is(err, errStore) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func userSessionCall(ctx context.Context, use func(context.Context, *SessionState) error) error {
	return use(ctx, must.Value(UserSession(ctx)))
}

func getFact(ctx context.Context, s *SessionState) error { _, _, err := s.Get(ctx, "fact"); return err }

func valueFact(ctx context.Context, s *SessionState) error {
	_, _, err := SessionValue[string](ctx, s, "fact")
	return err
}

func setFact(ctx context.Context, s *SessionState) error    { return s.Set(ctx, "fact", "x") }
func deleteFact(ctx context.Context, s *SessionState) error { return s.Delete(ctx, "fact") }
func clearAll(ctx context.Context, s *SessionState) error   { return s.Clear(ctx) }

func TestSessionValuesAreJSON(t *testing.T) {
	t.Parallel()
	ctx := inRequest(t, New("shop", WithStateKey(testSecret)), person("app", "", "alice"))
	session := must.Value(UserSession(ctx))
	must.OK(session.Set(ctx, "count", 3))

	_, _, wrongType := SessionValue[string](ctx, session, "count")
	unencodable := session.Set(ctx, "chan", make(chan int))

	if !strings.Contains(errText(wrongType), `session value "count"`) || !strings.Contains(errText(unencodable), `session value "chan"`) {
		t.Fatalf("got %v and %v", wrongType, unencodable)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestDeletingAndClearingChangeOnlyWhatIsThere(t *testing.T) {
	t.Parallel()
	ctx := inRequest(t, New("shop", WithStateKey(testSecret)), person("app", "", "alice"))
	session := must.Value(UserSession(ctx))
	must.OK(session.Delete(ctx, "nothing"))
	must.OK(session.Clear(ctx))
	must.OK(session.Set(ctx, "a", 1))
	must.OK(session.Set(ctx, "b", 2))
	must.OK(session.Delete(ctx, "a"))
	must.OK(session.Delete(ctx, "missing"))

	raw, _, _ := session.store.Get(ctx, stateCollection, session.key)

	if string(raw) != `{"value":{"state":{"b":2}}}` {
		t.Fatalf("got %s", raw)
	}
}

// TestStoredValuesThatAreNotSessionsAreIgnored stores objects Python
// FastMCP would not read as a session and reads them as an empty one.
func TestStoredValuesThatAreNotSessionsAreIgnored(t *testing.T) {
	t.Parallel()
	for _, stored := range []string{`{"value":5}`, `{"value":{"state":[1]}}`, `{"value":null}`} {
		t.Run(stored, func(t *testing.T) {
			t.Parallel()
			ctx := inRequest(t, New("shop", WithStateKey(testSecret)), person("app", "", "alice"))
			session := must.Value(UserSession(ctx))
			must.OK(session.store.Put(ctx, stateCollection, session.key, json.RawMessage(stored), store.NoExpiry))

			_, found, err := session.Get(ctx, "state")

			if found || err != nil {
				t.Fatalf("got %v, %v", found, err)
			}
		})
	}
}

// TestPythonsRulesAreRead reads the rules Python FastMCP writes for each
// kind of criterion.
func TestPythonsRulesAreRead(t *testing.T) {
	t.Parallel()
	stored := `{"value":[` +
		`{"enabled":false,"names":["a"],"keys":null,"version":{"gte":null,"lt":"2","eq":null},"tags":null,"components":["tool"],"match_all":false},` +
		`{"enabled":true,"names":null,"keys":["tool:b@1"],"version":{"gte":null,"lt":null,"eq":"1"},"tags":["x"],"components":null,"match_all":true}]}`
	s := New("rules", WithStateKey(testSecret))
	ctx := inRequest(t, s, person("app", "", "alice"))
	key, _ := callerRulesKey(ctx)
	must.OK(s.sessionStore().Put(ctx, stateCollection, key, json.RawMessage(stored), callerRulesTTL))

	got := s.callerRules(ctx)

	want := []visibilityRule{
		{false, Match{Names: []string{"a"}, Version: &VersionSpec{LT: "2"}, Components: []string{"tool"}}},
		{true, Match{Keys: []string{"tool:b@1"}, Version: &VersionSpec{EQ: "1"}, Tags: []string{"x"}, All: true}},
	}
	if gotJSON, wantJSON := rulesJSON(got), rulesJSON(want); gotJSON != wantJSON {
		t.Fatalf("got %s", gotJSON)
	}
}

func rulesJSON(rules []visibilityRule) string {
	out := make([]ruleRecord, len(rules))
	for i, r := range rules {
		out[i] = recordOf(r.enabled, r.match)
	}
	return string(mustJSON(out))
}

func TestRulesThatCannotBeReadDisableEverythingAndFailTheRequest(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*faultyStore, context.Context, string){
		"a failing store": func(f *faultyStore, _ context.Context, _ string) { f.failGet = true },
		"rules that are not a list": func(f *faultyStore, ctx context.Context, key string) {
			must.OK(f.Put(ctx, stateCollection, key, json.RawMessage(`{"value":5}`), callerRulesTTL))
		},
	}
	for name, fault := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &faultyStore{Memory: store.NewMemory()}
			logs := &countedLogs{}
			s := New("rules", WithStateKey(testSecret), WithSessionStore(st), WithLogger(slog.New(logs)))
			s.Disable(Match{Names: []string{"a"}})
			ctx := inRequest(t, s, person("app", "", "alice"))
			must.OK(EnableComponents(ctx, Match{All: true}))
			key, _ := callerRulesKey(ctx)
			fault(st, ctx, key)

			rules := rulesJSON(s.visibilityRules(ctx))
			preloaded := s.preloadCallerRules(withRequest(ctx, &request{server: s, rules: newCallerRulesCache()}), "tools/list")

			if rules != rulesJSON([]visibilityRule{{enabled: false, match: Match{Names: []string{"a"}}}, hideEverything[0]}) ||
				!errors.Is(preloaded, errRulesUnreadable) || len(logs.messages()) != 2 {
				t.Fatalf("got %s and %v, logged %q", rules, preloaded, logs.messages())
			}
		})
	}
}

func TestTheDefaultLimits(t *testing.T) {
	t.Parallel()
	s := New("limits", WithStateKey(testSecret))
	ctx := inRequest(t, s, person("app", "", "alice"))
	for i := range defaultMaxCallerRules {
		must.OK(DisableComponents(ctx, Match{Names: []string{strconv.Itoa(i)}}))
	}
	for range defaultMaxCallerSessions {
		must.Value(CreateSession(ctx))
	}
	session := must.Value(UserSession(ctx))

	pastRules := DisableComponents(ctx, Match{Names: []string{"one more"}})
	pastSize := session.Set(ctx, "big", strings.Repeat("x", defaultMaxSessionSize))
	_, pastSessions := CreateSession(ctx)

	if pastRules == nil || pastSize == nil || pastSessions == nil || s.sessions.sessionTTL() != 24*time.Hour {
		t.Fatalf("rules: %v, size: %v, sessions: %v, ttl: %v", pastRules, pastSize, pastSessions, s.sessions.sessionTTL())
	}
}

// creationFaults are the ways creating a session fails with the store,
// with the limit on sessions each needs.
var creationFaults = map[string]struct {
	limit int
	fault func(*faultyStore)
}{
	"reading the index":                   {1, func(f *faultyStore) { f.failGet = true }},
	"reading a session to trim the index": {1, func(f *faultyStore) { f.failStateGet = true }},
	"reading the session without a limit": {0, func(f *faultyStore) { f.failGet = true }},
}

func TestCreatingASessionReportsStoreFailures(t *testing.T) {
	t.Parallel()
	for name, c := range creationFaults {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &faultyStore{Memory: store.NewMemory()}
			s := New("shop", WithStateKey(testSecret), WithSessionStore(st), WithMaxCallerSessions(c.limit))
			ctx := inRequest(t, s, person("app", "", "alice"))
			must.Value(CreateSession(ctx))
			c.fault(st)

			if _, err := CreateSession(ctx); !errors.Is(err, errStore) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestResettingClearsRulesThatCannotBeRead(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	s := New("rules", WithStateKey(testSecret), WithSessionStore(st))
	ctx := inRequest(t, s, person("app", "", "alice"))
	key, _ := callerRulesKey(ctx)
	must.OK(st.Put(ctx, stateCollection, key, json.RawMessage(`{"value":{"not":"a list"}}`), time.Hour))

	err := ResetVisibility(ctx)

	if raw, _, _ := st.Get(ctx, stateCollection, key); err != nil || string(raw) != `{"value":[]}` {
		t.Fatalf("got %s, %v", raw, err)
	}
}

func TestWhoHasRules(t *testing.T) {
	t.Parallel()
	s := New("rules", WithStateKey(testSecret))
	cases := map[string]struct {
		ctx  context.Context
		want string
	}{
		"a caller":                            {as(t.Context(), person("app", "", "alice")), "user:"},
		"stdio":                               {withTransport(t.Context(), transportStdio), "process:_visibility_rules"},
		"in memory":                           {withTransport(t.Context(), transportInMemory), "process:_visibility_rules"},
		"a transport the server did not make": {withRequest(t.Context(), &request{server: s}), ""},
		"HTTP without a token":                {withRequest(withTransport(t.Context(), transportHTTP), &request{server: s}), ""},
		"no request and no transport":         {t.Context(), ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if key, _ := callerRulesKey(c.ctx); !strings.HasPrefix(key, c.want) || (c.want == "") != (key == "") {
				t.Fatalf("got %q", key)
			}
		})
	}
}

func TestARuleWithAKeyThatCannotMatchIsLogged(t *testing.T) {
	t.Parallel()
	logs := &countedLogs{}
	s := New("rules", WithStateKey(testSecret), WithLogger(slog.New(logs)))

	must.OK(DisableComponents(withTransport(inRequest(t, s, nil), transportInMemory), Match{Keys: []string{"tool:a"}}))

	if len(logs.messages()) != 1 {
		t.Fatalf("logged %q", logs.messages())
	}
}

// countedLogs is a slog handler that keeps the message of each record.
type countedLogs struct {
	mu   sync.Mutex
	msgs []string
}

func (c *countedLogs) Enabled(context.Context, slog.Level) bool { return true }

func (c *countedLogs) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, r.Message)
	return nil
}

func (c *countedLogs) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c *countedLogs) WithGroup(string) slog.Handler { return c }

func (c *countedLogs) messages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.msgs)
}
