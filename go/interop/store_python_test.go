//go:build interop

package interop_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/encrypted"
	"github.com/prefectlabs/fastmcp-go/store/file"
)

// storeScript is Python FastMCP's side of the shared-store contract. It
// writes the golden files the store packages' tests read, and reads stores
// that Go wrote.
const storeScript = "testdata/store_python.py"

// goldenDirs are the directories, under the repository root, that hold the
// files storeScript writes.
var goldenDirs = []string{"store/testdata", "store/file/testdata", "store/encrypted/testdata", "store/redis/testdata"}

// TestStoreGoldenFilesAreCurrent regenerates the golden files with Python
// and fails when they differ from the committed ones, so a change on either
// side shows up here.
func TestStoreGoldenFilesAreCurrent(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	// G204: every argument is a constant of this test or a directory it made.
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", storeScript, "golden", out) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range goldenDirs {
		got, want := readTree(t, filepath.Join(out, dir)), readTree(t, filepath.Join("..", dir))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s differs from what %s writes now; run `uv run --script interop/%s golden .` from the repository root", dir, storeScript, storeScript)
		}
	}
}

// readTree returns the contents of every file under dir, by path.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, path)) //nolint:gosec // a golden file this test lists
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// goEntries are the entries the Go stores write for Python to read.
var goEntries = []struct {
	collection, key, value string
	ttl                    time.Duration
}{
	{"mcp-oauth-proxy-clients", "https://claude.ai/oauth/claude-code-client-metadata", `{"client_id": "x", "redirect_uris": ["http://127.0.0.1:1/cb"]}`, store.NoExpiry},
	{"mcp-upstream-tokens", "a1b2c3", `{"access_token": "at-ключ", "n": [1, 2.5, null, true], "html": "<&>"}`, time.Hour},
	{"plain_collection", "plain_key", `{"n": 1}`, store.NoExpiry},
}

// pythonReads writes each entry in goEntries to s, then has Python read
// them back through the store the spec describes, and checks the values.
func pythonReads(t *testing.T, s store.Store, spec map[string]any) {
	t.Helper()
	var keys [][2]string
	for _, e := range goEntries {
		if err := s.Put(t.Context(), e.collection, e.key, json.RawMessage(e.value), e.ttl); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, [2]string{e.collection, e.key})
	}
	spec["entries"] = keys
	specFile := filepath.Join(t.TempDir(), "spec.json")
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(specFile, data, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	// G204: every argument is a constant of this test or a file it wrote.
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", storeScript, "read", specFile) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []json.RawMessage
	if err := json.Unmarshal(stdout, &got); err != nil || len(got) != len(goEntries) {
		t.Fatalf("%v in %q", err, stdout)
	}
	for i, e := range goEntries {
		if !sameJSON(got[i], e.value) {
			t.Errorf("Python read %s/%s as %s, want %s", e.collection, e.key, got[i], e.value)
		}
	}
}

func sameJSON(got json.RawMessage, want string) bool {
	var g, w any
	return json.Unmarshal(got, &g) == nil && json.Unmarshal([]byte(want), &w) == nil && reflect.DeepEqual(g, w)
}

func openTree(t *testing.T) (*file.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := file.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func TestPythonReadsAFileTreeGoWrote(t *testing.T) {
	t.Parallel()
	s, dir := openTree(t)
	pythonReads(t, s, map[string]any{"tree": dir})
}

func TestPythonReadsAnEncryptedFileTreeGoWrote(t *testing.T) {
	t.Parallel()
	tree, dir := openTree(t)
	signing, err := encrypted.KeyFromSecret("go-client-secret", "fastmcp-jwt-signing-key")
	if err != nil {
		t.Fatal(err)
	}
	key, err := encrypted.KeyFromSecret(signing, "fastmcp-storage-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	s, err := encrypted.New(tree, key)
	if err != nil {
		t.Fatal(err)
	}
	pythonReads(t, s, map[string]any{"tree": dir, "fernet_key": key})
}
