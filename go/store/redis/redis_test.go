package redis_test

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/encrypted"
	"github.com/prefectlabs/fastmcp-go/store/redis"
	"github.com/prefectlabs/fastmcp-go/store/storetest"
)

// TestStore opens a client for each check, because storetest runs the
// expiry checks in synctest bubbles: a client shared with them would carry
// what go-redis makes in one bubble, such as the timers it pools across
// clients, into another.
func TestStore(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(t *testing.T) store.Store {
		t.Helper()
		return redis.New(client(t))
	})
}

// pythonRedis is testdata/python-redis.json: what
// interop/testdata/store_python.py's py-key-value Redis stores set, by
// Redis key, without and with FastMCP's Fernet wrapper.
type pythonRedis struct {
	StorageKey string               `json:"storage_key"`
	Plain      map[string]pythonSet `json:"plain"`
	Encrypted  map[string]pythonSet `json:"encrypted"`
}

// pythonSet is one SET: the value, and the EX seconds or null.
type pythonSet struct {
	Value string `json:"value"`
	EX    *int   `json:"ex"`
}

func readPythonRedis(t *testing.T) pythonRedis {
	t.Helper()
	data, err := os.ReadFile("testdata/python-redis.json")
	if err != nil {
		t.Fatal(err)
	}
	var py pythonRedis
	if err := json.Unmarshal(data, &py); err != nil {
		t.Fatal(err)
	}
	return py
}

// load sets each of Python's values in Redis, with prefix added to its
// collection so that runs do not share keys.
func load(t *testing.T, c *goredis.Client, sets map[string]pythonSet, prefix string) {
	t.Helper()
	for key, set := range sets {
		var ex time.Duration
		if set.EX != nil {
			ex = time.Duration(*set.EX) * time.Second
		}
		if err := c.Set(t.Context(), prefix+key, set.Value, ex).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

// pythonEntries are the entries the Python stores hold. An empty value is
// an entry that has expired.
var pythonEntries = []struct{ collection, key, value string }{
	{
		"mcp-oauth-proxy-clients", "https://claude.ai/oauth/claude-code-client-metadata",
		`{"client_id": "https://claude.ai/oauth/claude-code-client-metadata", "redirect_uris": ["http://127.0.0.1:33418/callback"], "scope": "read write"}`,
	},
	{"mcp-upstream-tokens", "a1b2c3", `{"access_token": "at-ключ", "expires_in": 3600, "nested": {"list": [1, 2.5, null, true]}}`},
	{"plain_collection", "plain_key", `{"n": 1}`},
	{"mcp-oauth-proxy-clients", "expired", ``},
}

func TestStoreReadsWhatPythonWrote(t *testing.T) {
	t.Parallel()
	c := client(t)
	py := readPythonRedis(t)
	prefix := rand.Text() + "-"
	load(t, c, py.Plain, "plain-"+prefix)
	load(t, c, py.Encrypted, "encrypted-"+prefix)
	secret, err := encrypted.New(redis.New(c), py.StorageKey)
	if err != nil {
		t.Fatal(err)
	}
	stores := []struct {
		prefix string
		store  store.Store
	}{
		{"plain-" + prefix, redis.New(c)},
		{"encrypted-" + prefix, secret},
	}
	for _, s := range stores {
		for _, e := range pythonEntries {
			got, ok, err := s.store.Get(t.Context(), s.prefix+e.collection, e.key)
			if err != nil || ok != (e.value != "") || ok && !sameJSON(got, e.value) {
				t.Errorf("%s%s/%s: got %s, %v, %v; want %s", s.prefix, e.collection, e.key, got, ok, err, e.value)
			}
		}
	}
}

// isoTime is the form Python's datetime.isoformat writes.
var isoTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}\+00:00$`)

func TestPutWritesPythonsDocument(t *testing.T) {
	t.Parallel()
	c := client(t)
	collection := "put-" + rand.Text()
	if err := redis.New(c).Put(t.Context(), collection, "k", json.RawMessage(`{"a": 1}`), time.Hour); err != nil {
		t.Fatal(err)
	}

	raw, err := c.Get(t.Context(), collection+"::k").Bytes()
	var doc map[string]any
	decodeErr := json.Unmarshal(raw, &doc)

	if joined := errors.Join(err, decodeErr); joined != nil {
		t.Fatal(joined)
	}
	created, _ := doc["created_at"].(string)
	expires, _ := doc["expires_at"].(string)
	delete(doc, "created_at")
	delete(doc, "expires_at")
	want := map[string]any{"collection": collection, "key": "k", "value": map[string]any{"a": 1.0}, "version": 1.0}
	if !reflect.DeepEqual(doc, want) || !isoTime.MatchString(created) || !isoTime.MatchString(expires) {
		t.Errorf("got %s", raw)
	}
}

// TestPutSetsTheRedisExpiryAsPythonDoes runs in a synctest bubble, whose
// clock does not move between building the entry and computing the EX
// seconds, so the seconds are the TTL's, truncated. With a real clock they
// are usually one less, as Python's are; python_interop_test.go checks
// that.
func TestPutSetsTheRedisExpiryAsPythonDoes(t *testing.T) {
	t.Parallel()
	c := client(t)
	collection := "ttl-" + rand.Text()
	cases := []struct {
		key  string
		ttl  time.Duration
		want time.Duration
	}{
		{"whole", time.Hour, time.Hour},
		{"fraction", 90*time.Second + 500*time.Millisecond, 90 * time.Second},
		{"short", 300 * time.Millisecond, time.Second},
	}
	for _, tc := range cases {
		// The client the bubble uses is its own; see TestStore.
		synctest.Test(t, func(t *testing.T) {
			if err := redis.New(client(t)).Put(t.Context(), collection, tc.key, json.RawMessage(`{}`), tc.ttl); err != nil {
				t.Fatal(err)
			}
		})
		// PTTL reports what is left, which is less than the EX by the
		// real time between the SET and the PTTL.
		got, err := c.PTTL(t.Context(), collection+"::"+tc.key).Result()
		if err != nil || got > tc.want || got < tc.want-time.Second {
			t.Errorf("%s: Redis PTTL is %v, %v; want at most %v", tc.key, got, err, tc.want)
		}
	}
}

func TestNoExpirySetsNoRedisExpiry(t *testing.T) {
	t.Parallel()
	c := client(t)
	collection := "ttl-" + rand.Text()
	if err := redis.New(c).Put(t.Context(), collection, "k", json.RawMessage(`{}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}

	if got, err := c.TTL(t.Context(), collection+"::k").Result(); err != nil || got != -1 {
		t.Errorf("Redis TTL is %v, %v; want -1", got, err)
	}
}

func TestAValueThatIsNotAnEntryReadsAsMissing(t *testing.T) {
	t.Parallel()
	c := client(t)
	collection := "corrupt-" + rand.Text()
	if err := c.Set(t.Context(), collection+"::k", "not json", 0).Err(); err != nil {
		t.Fatal(err)
	}
	s := redis.New(c)

	_, ok, err := s.Get(t.Context(), collection, "k")
	removed, delErr := s.Delete(t.Context(), collection, "k")
	exists, existsErr := c.Exists(t.Context(), collection+"::k").Result()

	if ok || err != nil || removed || delErr != nil || exists != 0 || existsErr != nil {
		t.Errorf("Get: %v, %v; Delete: %v, %v; then exists: %v, %v", ok, err, removed, delErr, exists, existsErr)
	}
}

func TestPutRejectsAnInvalidValue(t *testing.T) {
	t.Parallel()
	if err := redis.New(client(t)).Put(t.Context(), "c", "k", json.RawMessage(`[]`), store.NoExpiry); !errors.Is(err, store.ErrInvalidValue) {
		t.Errorf("got %v", err)
	}
}

func TestEveryCallReportsAClosedClient(t *testing.T) {
	t.Parallel()
	c := client(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	s := redis.New(c)

	_, _, getErr := s.Get(t.Context(), "c", "k")
	putErr := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry)
	_, delErr := s.Delete(t.Context(), "c", "k")
	_, putIfAbsentErr := s.PutIfAbsent(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry)

	for _, err := range []error{getErr, putErr, delErr, putIfAbsentErr} {
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Errorf("got %v", err)
		}
	}
}

// A key that holds another Redis type cannot be read, so PutIfAbsent
// cannot tell whether it is free and reports the error.
func TestPutIfAbsentReportsAKeyItCannotRead(t *testing.T) {
	t.Parallel()
	c := client(t)
	collection := "put_if_absent_" + rand.Text()
	if err := c.LPush(t.Context(), collection+"::k", "x").Err(); err != nil {
		t.Fatal(err)
	}
	stored, err := redis.New(c).PutIfAbsent(t.Context(), collection, "k", json.RawMessage(`{}`), store.NoExpiry)
	if stored || err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Errorf("got %v, %v", stored, err)
	}
}

func sameJSON(got json.RawMessage, want string) bool {
	var g, w any
	return json.Unmarshal(got, &g) == nil && json.Unmarshal([]byte(want), &w) == nil && reflect.DeepEqual(g, w)
}
