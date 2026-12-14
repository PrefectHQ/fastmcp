//go:build interop

package redis_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/encrypted"
	"github.com/prefectlabs/fastmcp-go/store/redis"
)

// storeScript is Python FastMCP's side of the shared-store contract, in
// the root module's interop tests.
const storeScript = "../../interop/testdata/store_python.py"

// TestPythonReadsWhatGoWrote writes entries with the Go store, without and
// with encryption, then has py-key-value's RedisStore, wrapped as FastMCP
// wraps it, read them from the same Redis database.
func TestPythonReadsWhatGoWrote(t *testing.T) {
	t.Parallel()
	c := client(t)
	key := readPythonRedis(t).StorageKey
	secret, err := encrypted.New(redis.New(c), key)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string
		store     store.Store
		fernetKey string
	}{
		{"plain", redis.New(c), ""},
		{"encrypted", secret, key},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			collection := "go-" + rand.Text()
			values := map[string]string{
				"https://claude.ai/oauth/claude-code-client-metadata": `{"client_id": "x", "redirect_uris": ["http://127.0.0.1:1/cb"]}`,
				"a1b2c3": `{"access_token": "at-ключ", "n": [1, 2.5, null, true], "html": "<&>"}`,
			}
			var entries [][2]string
			var want []string
			for k, v := range values {
				if err := tc.store.Put(t.Context(), collection, k, json.RawMessage(v), time.Hour); err != nil {
					t.Fatal(err)
				}
				entries = append(entries, [2]string{collection, k})
				want = append(want, v)
			}

			got := pythonRead(t, map[string]any{"redis_url": redisURL, "fernet_key": tc.fernetKey, "entries": entries}, len(entries))

			for i := range want {
				if !sameJSON(got[i], want[i]) {
					t.Errorf("Python read %v as %s, want %s", entries[i], got[i], want[i])
				}
			}
		})
	}
}

// TestPutSetsTheSameRedisExpiryAsPython has Python's RedisStore and the Go
// store each put entries with the same TTLs, with the real clock, and
// compares the Redis TTLs read right after each put.
func TestPutSetsTheSameRedisExpiryAsPython(t *testing.T) {
	t.Parallel()
	c := client(t)
	ttls := map[string]float64{"k60": 60, "k3600": 3600, "k1.5": 1.5, "k0.5": 0.5}
	var python map[string]int64
	runScript(t, storeScript, "ex", map[string]any{"redis_url": redisURL, "collection": "py-" + rand.Text(), "ttls": ttls}, &python)

	s := redis.New(c)
	collection := "go-" + rand.Text()
	got := map[string]int64{}
	for key, seconds := range ttls {
		if err := s.Put(t.Context(), collection, key, json.RawMessage(`{}`), time.Duration(seconds*float64(time.Second))); err != nil {
			t.Fatal(err)
		}
		ttl, err := c.TTL(t.Context(), collection+"::"+key).Result()
		if err != nil {
			t.Fatal(err)
		}
		got[key] = int64(ttl / time.Second)
	}

	if !reflect.DeepEqual(got, python) {
		t.Errorf("Go set Redis TTLs %v, Python %v", got, python)
	}
}

// pythonRead runs the script's read command with spec and returns the n
// values it prints.
func pythonRead(t *testing.T, spec map[string]any, n int) []json.RawMessage {
	t.Helper()
	var got []json.RawMessage
	runScript(t, storeScript, "read", spec, &got)
	if len(got) != n {
		t.Fatalf("Python printed %d values, want %d", len(got), n)
	}
	return got
}

// runScript runs the script's command with spec, and decodes what it
// prints into out.
func runScript(t *testing.T, script, command string, spec map[string]any, out any) {
	t.Helper()
	specFile := filepath.Join(t.TempDir(), "spec.json")
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(specFile, data, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	// The first uv run downloads Python FastMCP.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	// G204: every argument is a constant of this test or a file it wrote.
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", script, command, specFile) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stdout, out); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}
}
