package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/store"
)

// countingStore counts the reads of a memory store, records the time to
// live of the last write of each key, and fails reads of callers' rules
// while failRules is set.
type countingStore struct {
	store.Store
	gets      atomic.Int64
	failRules atomic.Bool
	mu        sync.Mutex
	ttls      map[string]time.Duration
}

func newCountingStore() *countingStore {
	return &countingStore{Store: store.NewMemory(), ttls: map[string]time.Duration{}}
}

func (c *countingStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	c.gets.Add(1)
	if c.failRules.Load() && strings.HasPrefix(key, "user:") {
		return nil, false, errors.New("store down")
	}
	return c.Store.Get(ctx, collection, key)
}

func (c *countingStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	c.mu.Lock()
	c.ttls[key] = ttl
	c.mu.Unlock()
	return c.Store.Put(ctx, collection, key, value, ttl)
}

func (c *countingStore) PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	c.ttls[key] = ttl
	c.mu.Unlock()
	return c.Store.PutIfPresent(ctx, collection, key, value, ttl)
}

func (c *countingStore) ttlOf(key string) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ttls[key]
}

func TestACallerWithoutATokenOnAConnectionTheServerDidNotMakeHasNoRules(t *testing.T) {
	t.Parallel()
	s := callerRulesServer(func(s *fastmcp.Server) { s.Disable(fastmcp.Match{Tags: []string{"internal"}}) })
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.MCP() },
		&mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	shown := sessionCall(t, connectHTTP(t, srv.URL), "show", struct{}{})
	other := listed(t, connectHTTP(t, srv.URL))

	if !strings.HasPrefix(shown, "error: Error calling tool 'show': fastmcp: visibility rules for one caller need a caller") || slicesContain(other, "tool secret") {
		t.Fatalf("show: %s\nanother caller lists %q", shown, other)
	}
}

// rulesServer keeps its sessions in st, and has n tools besides a public
// one, a secret one, and tools that hide the secret one and hide it and
// list in the same request.
func rulesServer(st store.Store, n int, opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("rules", append([]fastmcp.ServerOption{withTestStateKey(), quiet(), fastmcp.WithSessionStore(st)}, opts...)...)
	for i := range n {
		fastmcp.AddTool(s, fmt.Sprintf("t%03d", i), hello)
	}
	fastmcp.AddTool(s, "public", hello)
	fastmcp.AddTool(s, "secret", hello)
	addRuleTool(s, "hide", hideSecret)
	fastmcp.AddTool(s, "hide_and_list", func(ctx context.Context, _ struct{}) (string, error) {
		if err := hideSecret(ctx); err != nil {
			return "", err
		}
		tools, err := fastmcp.ListTools(ctx)
		names := []string{}
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		return strings.Join(names, ","), err
	})
	return s
}

func hideSecret(ctx context.Context) error {
	return fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"secret"}, Components: []string{"tool"}})
}

// failingRequests are requests that use the caller's rules, each with
// what it answers.
var failingRequests = map[string]func(context.Context, *mcp.ClientSession) string{
	"tools/list": func(ctx context.Context, cs *mcp.ClientSession) string {
		_, err := cs.ListTools(ctx, nil)
		return fmt.Sprint(err)
	},
	"tools/call of a tool the caller may see": func(ctx context.Context, cs *mcp.ClientSession) string {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "public"})
		return fmt.Sprint(err)
	},
	"tools/call of a tool the caller hid": func(ctx context.Context, cs *mcp.ClientSession) string {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "secret"})
		return fmt.Sprint(err)
	},
}

func TestRulesThatCannotBeReadFailTheRequest(t *testing.T) {
	t.Parallel()
	for name, request := range failingRequests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := newCountingStore()
			alice := connectAs(t, rulesServer(st, 0), "alice")
			sessionCall(t, alice, "hide", struct{}{})
			st.failRules.Store(true)

			got := request(t.Context(), alice)

			if !strings.HasSuffix(got, "Internal server error") || strings.Contains(got, "store down") {
				t.Fatalf("got %s", got)
			}
		})
	}
}

// readsPerRequest are requests whose reads of the store
// TestTheCallersRulesAreReadOncePerRequest counts.
var readsPerRequest = map[string]func(context.Context, *mcp.ClientSession) error{
	"tools/list": func(ctx context.Context, cs *mcp.ClientSession) error {
		_, err := cs.ListTools(ctx, nil)
		return err
	},
	"tools/call": func(ctx context.Context, cs *mcp.ClientSession) error {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "t000"})
		return err
	},
}

func TestTheCallersRulesAreReadOncePerRequest(t *testing.T) {
	t.Parallel()
	for name, request := range readsPerRequest {
		for _, n := range []int{10, 100} {
			t.Run(fmt.Sprint(name, "/", n), func(t *testing.T) {
				t.Parallel()
				st := newCountingStore()
				alice := connectAs(t, rulesServer(st, n), "alice")
				sessionCall(t, alice, "hide", struct{}{})
				st.gets.Store(0)

				err := request(t.Context(), alice)

				if reads := st.gets.Load(); err != nil || reads != 1 {
					t.Fatalf("%d reads, %v", reads, err)
				}
			})
		}
	}
}

// TestAListenerReadsTheRulesOnceForAListThatMayHaveChanged hides a tool
// while the caller listens. The call reads the rules twice, and each time
// the server may notify the listener it reads them once more, however many
// tools there are. On a busy machine the SDK can send two notifications
// for one change, so the test counts them.
func TestAListenerReadsTheRulesOnceForAListThatMayHaveChanged(t *testing.T) {
	t.Parallel()
	for _, n := range []int{10, 100} {
		st := newCountingStore()
		s := rulesServer(st, n)
		var notified atomic.Int64
		s.MCP().AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "notifications/tools/list_changed" {
					notified.Add(1)
				}
				return next(ctx, method, req)
			}
		})
		heard := listenAs(t, s, "alice")
		st.gets.Store(0)
		notified.Store(0)

		sessionCall(t, connectAs(t, s, "alice"), "hide", struct{}{})
		<-heard

		// The reads are loaded first: a notification is counted before
		// the read it causes.
		reads := st.gets.Load()
		if most := 2 + notified.Load(); reads > most {
			t.Fatalf("%d tools: %d reads, want at most %d", n, reads, most)
		}
	}
}

func TestARuleChangeAppliesToTheRestOfItsRequest(t *testing.T) {
	t.Parallel()
	alice := connectAs(t, rulesServer(newCountingStore(), 0), "alice")

	got := sessionCall(t, alice, "hide_and_list", struct{}{})

	if got != "hide,hide_and_list,public" {
		t.Fatalf("got %s", got)
	}
}

func storedRules(t *testing.T, st store.Store, token string) string {
	t.Helper()
	key := strings.Replace(pythonSessionKey(token, "_visibility_rules"), "session:", "user:", 1)
	raw, _, err := st.Get(t.Context(), "fastmcp_state", key)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestARuleIdenticalToAnEarlierOneReplacesIt(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	s := rulesServer(st, 0)
	addRuleTool(s, "show", func(ctx context.Context) error {
		return fastmcp.EnableComponents(ctx, fastmcp.Match{Names: []string{"secret"}, Components: []string{"tool"}})
	})
	alice := connectAs(t, s, "alice")
	for _, tool := range []string{"hide", "show", "hide"} {
		sessionCall(t, alice, tool, struct{}{})
	}

	got := storedRules(t, st, "alice")

	want := `{"value":[` +
		`{"enabled":true,"names":["secret"],"keys":null,"version":null,"tags":null,"components":["tool"],"match_all":false},` +
		`{"enabled":false,"names":["secret"],"keys":null,"version":null,"tags":null,"components":["tool"],"match_all":false}]}`
	if got != want {
		t.Fatalf("got %s", got)
	}
}

// ruleLimits are servers' limits on a caller's rules, with what the third
// distinct rule answers.
var ruleLimits = map[string]struct {
	opts []fastmcp.ServerOption
	want string
}{
	"two":      {[]fastmcp.ServerOption{fastmcp.WithMaxCallerRules(2)}, "error: Error calling tool 'hide_tool': fastmcp: the caller has 2 visibility rules, the most the server allows (see WithMaxCallerRules)"},
	"no limit": {[]fastmcp.ServerOption{fastmcp.WithMaxCallerRules(0)}, "done"},
	"default":  {nil, "done"},
}

func TestACallerHasAtMostTheRulesTheServerAllows(t *testing.T) {
	t.Parallel()
	for name, limit := range ruleLimits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := rulesServer(store.NewMemory(), 0, limit.opts...)
			fastmcp.AddTool(s, "hide_tool", func(ctx context.Context, a struct {
				Name string `json:"name"`
			},
			) (string, error) {
				return "done", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{a.Name}})
			})
			alice := connectAs(t, s, "alice")
			sessionCall(t, alice, "hide_tool", map[string]string{"name": "a"})
			sessionCall(t, alice, "hide_tool", map[string]string{"name": "b"})

			got := sessionCall(t, alice, "hide_tool", map[string]string{"name": "c"})

			if got != limit.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}

// sizeLimits are servers' limits on one session's state, with what
// storing a 100-byte value answers.
var sizeLimits = map[string]struct {
	opts []fastmcp.ServerOption
	want string
}{
	"64 bytes": {[]fastmcp.ServerOption{fastmcp.WithMaxSessionSize(64)}, "error: Error calling tool 'add_to_cart': fastmcp: the session's state would take 133 bytes, more than the 64 the server allows (see WithMaxSessionSize)"},
	"no limit": {[]fastmcp.ServerOption{fastmcp.WithMaxSessionSize(0)}, "1"},
	"default":  {nil, "1"},
}

func TestASessionHoldsAtMostTheStateTheServerAllows(t *testing.T) {
	t.Parallel()
	for name, limit := range sizeLimits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			alice := connectAs(t, userCartServer(limit.opts...), "alice")

			got := sessionCall(t, alice, "add_to_cart", itemArgs{strings.Repeat("x", 100)})

			if got != limit.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}

// sessionTTLs are servers' session lifetimes, with the time to live of a
// session that create_session made and then a tool changed.
var sessionTTLs = map[string]struct {
	opts []fastmcp.ServerOption
	want time.Duration
}{
	"an hour": {[]fastmcp.ServerOption{fastmcp.WithSessionTTL(time.Hour)}, time.Hour},
	"forever": {[]fastmcp.ServerOption{fastmcp.WithSessionTTL(0)}, store.NoExpiry},
	"default": {nil, 24 * time.Hour},
}

func TestASessionExpiresAfterTheTimeTheServerSets(t *testing.T) {
	t.Parallel()
	for name, ttl := range sessionTTLs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := newCountingStore()
			alice := connectAs(t, sessionCartServer(append(ttl.opts, fastmcp.WithSessionStore(st))...), "alice")
			id := create(t, alice)
			created := st.ttlOf(pythonSessionKey("alice", string(id)))
			sessionCall(t, alice, "add_to_cart", cartArgs{id, "apple"})

			changed := st.ttlOf(pythonSessionKey("alice", string(id)))

			if created != ttl.want || changed != ttl.want {
				t.Fatalf("created with %v, changed with %v", created, changed)
			}
		})
	}
}

func TestAUserSessionDoesNotExpire(t *testing.T) {
	t.Parallel()
	st := newCountingStore()
	alice := connectAs(t, userCartServer(fastmcp.WithSessionStore(st), fastmcp.WithSessionTTL(time.Hour)), "alice")

	sessionCall(t, alice, "add_to_cart", itemArgs{"apple"})

	if got := st.ttlOf(pythonSessionKey("alice", "_user")); got != store.NoExpiry {
		t.Fatalf("got %v", got)
	}
}

func TestAnInProcessListSeesARuleAnotherRequestAdded(t *testing.T) {
	t.Parallel()
	s := rulesServer(store.NewMemory(), 0)
	started, release := make(chan struct{}), make(chan struct{})
	fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
		close(started)
		<-release
		tools, err := fastmcp.ListTools(ctx)
		names := []string{}
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		return strings.Join(names, ","), err
	})
	done := make(chan string)
	go func() { done <- sessionCall(t, connectAs(t, s, "alice"), "slow", struct{}{}) }()
	<-started
	sessionCall(t, connectAs(t, s, "alice"), "hide", struct{}{})
	close(release)

	got := <-done

	if got != "hide,hide_and_list,public,slow" {
		t.Fatalf("got %s", got)
	}
}

// sessionLimits are servers' limits on a caller's live sessions, with
// what create_session answers after two sessions, and after one of them
// ends.
var sessionLimits = map[string]struct {
	opts        []fastmcp.ServerOption
	full, freed string
}{
	"two": {
		[]fastmcp.ServerOption{fastmcp.WithMaxCallerSessions(2)},
		"error: fastmcp: the caller has 2 sessions, the most the server allows (see WithMaxCallerSessions); end one with end_session first",
		"a session",
	},
	"no limit": {[]fastmcp.ServerOption{fastmcp.WithMaxCallerSessions(0)}, "a session", "a session"},
	"default":  {nil, "a session", "a session"},
}

func TestACallerHasAtMostTheLiveSessionsTheServerAllows(t *testing.T) {
	t.Parallel()
	for name, limit := range sessionLimits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			alice := connectAs(t, sessionCartServer(limit.opts...), "alice")
			first := create(t, alice)
			create(t, alice)
			createAnother := func() string {
				got := sessionCall(t, alice, "create_session", struct{}{})
				if uuid4.MatchString(got) {
					return "a session"
				}
				return got
			}

			full := createAnother()
			sessionCall(t, alice, "end_session", cartArgs{SessionID: first})
			freed := createAnother()

			if full != limit.full || freed != limit.freed {
				t.Fatalf("full: %s\nfreed: %s", full, freed)
			}
		})
	}
}

func TestAnotherCallersSessionsDoNotCount(t *testing.T) {
	t.Parallel()
	s := sessionCartServer(fastmcp.WithMaxCallerSessions(1))
	create(t, connectAs(t, s, "alice"))

	got := create(t, connectAs(t, s, "bob"))

	if !uuid4.MatchString(string(got)) {
		t.Fatalf("got %s", got)
	}
}

func TestVariantsOfARuleThatSelectTheSameCountOnce(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	s := rulesServer(st, 0)
	variants := [][]string{{"b", "a"}, {"a", "b", "a"}, {"a", "b"}}
	for i, names := range variants {
		addRuleTool(s, fmt.Sprint("variant", i), func(ctx context.Context) error {
			return fastmcp.DisableComponents(ctx, fastmcp.Match{Names: names, Tags: []string{"y", "x", "y"}})
		})
	}
	alice := connectAs(t, s, "alice")
	for i := range variants {
		sessionCall(t, alice, fmt.Sprint("variant", i), struct{}{})
	}

	got := storedRules(t, st, "alice")

	want := `{"value":[{"enabled":false,"names":["a","b"],"keys":null,"version":null,"tags":["x","y"],"components":null,"match_all":false}]}`
	if got != want {
		t.Fatalf("got %s", got)
	}
}
