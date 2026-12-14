package file_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/file"
	"github.com/prefectlabs/fastmcp-go/store/storetest"
)

// open returns a store in a new temporary directory.
func open(t *testing.T) *file.Store {
	t.Helper()
	return openAt(t, t.TempDir())
}

func openAt(t *testing.T, dir string) *file.Store {
	t.Helper()
	s, err := file.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStore(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(t *testing.T) store.Store {
		t.Helper()
		return open(t)
	})
}

// pythonEntries are the entries interop/testdata/store_python.py writes to
// testdata/python-tree. An empty value is an entry that has expired.
var pythonEntries = []struct{ collection, key, value string }{
	{
		"mcp-oauth-proxy-clients", "https://claude.ai/oauth/claude-code-client-metadata",
		`{"client_id": "https://claude.ai/oauth/claude-code-client-metadata", "redirect_uris": ["http://127.0.0.1:33418/callback"], "scope": "read write"}`,
	},
	{"mcp-upstream-tokens", "a1b2c3", `{"access_token": "at-ключ", "expires_in": 3600, "nested": {"list": [1, 2.5, null, true]}}`},
	{"plain_collection", "plain_key", `{"n": 1}`},
	{"mcp-oauth-proxy-clients", "expired", ``},
}

// copyTree copies testdata/python-tree to a temporary directory, so tests
// can change it.
func copyTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/python-tree")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStoreReadsATreePythonWrote(t *testing.T) {
	t.Parallel()
	s := openAt(t, copyTree(t))
	for _, e := range pythonEntries {
		got, ok, err := s.Get(t.Context(), e.collection, e.key)
		if err != nil || ok != (e.value != "") || ok && !sameJSON(got, e.value) {
			t.Errorf("%s/%s: got %s, %v, %v; want %s", e.collection, e.key, got, ok, err, e.value)
		}
	}
}

func TestStoreWritesTheFilesPythonWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openAt(t, dir)
	for _, e := range pythonEntries {
		if err := s.Put(t.Context(), e.collection, e.key, json.RawMessage(`{}`), store.NoExpiry); err != nil {
			t.Fatal(err)
		}
	}

	got, want := files(t, os.DirFS(dir)), files(t, os.DirFS("testdata/python-tree"))

	if !slices.Equal(got, want) {
		t.Errorf("got files %q\nwant %q", got, want)
	}
}

// files lists the data files in fsys, excluding the root's advisory lock.
func files(t *testing.T, fsys fs.FS) []string {
	t.Helper()
	var paths []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if d.Type().IsRegular() && path != ".fastmcp-put-if-absent.lock" {
			paths = append(paths, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func sameJSON(got json.RawMessage, want string) bool {
	var g, w any
	return json.Unmarshal(got, &g) == nil && json.Unmarshal([]byte(want), &w) == nil && reflect.DeepEqual(g, w)
}

func TestStoreRejectsCollectionNamesPythonRejects(t *testing.T) {
	t.Parallel()
	s := open(t)
	for _, c := range []string{"", "S_tokens", "H_tokens"} {
		_, _, getErr := s.Get(t.Context(), c, "k")
		putErr := s.Put(t.Context(), c, "k", json.RawMessage(`{}`), store.NoExpiry)
		_, delErr := s.Delete(t.Context(), c, "k")
		_, putIfAbsentErr := s.PutIfAbsent(t.Context(), c, "k", json.RawMessage(`{}`), store.NoExpiry)
		if getErr == nil || putErr == nil || delErr == nil || putIfAbsentErr == nil {
			t.Errorf("collection %q: Get %v, Put %v, Delete %v, PutIfAbsent %v", c, getErr, putErr, delErr, putIfAbsentErr)
		}
	}
}

func TestGetFailsOnAFileThatIsNotAnEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "c", "k.json"), "not json")

	_, ok, err := openAt(t, dir).Get(t.Context(), "c", "k")

	if ok || err == nil {
		t.Errorf("got %v, %v", ok, err)
	}
}

func writeFile(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestADirectoryInPlaceOfAKeyFileIsAnError puts a non-empty directory
// where the key's file belongs, so reading, replacing, and removing the
// file all fail.
func TestADirectoryInPlaceOfAKeyFileIsAnError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "c", "k.json", "inside"), "")
	s := openAt(t, dir)

	_, _, getErr := s.Get(t.Context(), "c", "k")
	putErr := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry)
	_, delErr := s.Delete(t.Context(), "c", "k")
	_, putIfAbsentErr := s.PutIfAbsent(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry)

	if getErr == nil || putErr == nil || delErr == nil || putIfAbsentErr == nil {
		t.Errorf("Get %v, Put %v, Delete %v, PutIfAbsent %v", getErr, putErr, delErr, putIfAbsentErr)
	}
	if got := files(t, os.DirFS(dir)); !slices.Equal(got, []string{"c/k.json/inside"}) {
		t.Errorf("the tree holds %q", got)
	}
}

func TestPutLeavesNoTemporaryFileWhenItFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "c", "k.json", "inside"), "")

	_ = openAt(t, dir).Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry)

	if got := files(t, os.DirFS(dir)); !slices.Equal(got, []string{"c/k.json/inside"}) {
		t.Errorf("the tree holds %q", got)
	}
}

func TestPutFailsWhenTheCollectionIsAFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "c"), "")

	s := openAt(t, dir)
	if err := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry); err == nil {
		t.Error("Put succeeded")
	}
	if _, err := s.PutIfAbsent(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry); err == nil {
		t.Error("PutIfAbsent succeeded")
	}
}

func TestPutRejectsAnInvalidValue(t *testing.T) {
	t.Parallel()
	if err := open(t).Put(t.Context(), "c", "k", json.RawMessage(`[]`), store.NoExpiry); err == nil {
		t.Error("Put stored an array")
	}
}

func TestNewFailsWhenTheDirectoryIsAFile(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "f")
	writeFile(t, name, "")

	if _, err := file.New(filepath.Join(name, "store")); err == nil {
		t.Error("New succeeded under a file")
	}
}

func TestAnExpiredEntryStaysOnDiskUntilDeleted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		s := openAt(t, dir)
		if err := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), time.Minute); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)

		_, ok, err := s.Get(t.Context(), "c", "k")
		before := files(t, os.DirFS(dir))
		removed, derr := s.Delete(t.Context(), "c", "k")
		after := files(t, os.DirFS(dir))

		if ok || err != nil || removed || derr != nil {
			t.Errorf("Get: %v, %v; Delete: %v, %v", ok, err, removed, derr)
		}
		if !slices.Equal(before, []string{"c/k.json"}) || len(after) != 0 {
			t.Errorf("files before Delete %q, after %q", before, after)
		}
	})
}

func TestDeleteRemovesAFileThatIsNotAnEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "c", "k.json"), "{")

	removed, err := openAt(t, dir).Delete(t.Context(), "c", "k")

	if removed || err != nil || len(files(t, os.DirFS(dir))) != 0 {
		t.Errorf("Delete: %v, %v; files left: %q", removed, err, files(t, os.DirFS(dir)))
	}
}

func TestCullRemovesExpiredEntriesOnly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		s := openAt(t, dir)
		puts := []struct {
			collection, key string
			ttl             time.Duration
		}{
			{"c", "short", time.Minute},
			{"c", "long", time.Hour},
			{"c", "forever", store.NoExpiry},
			{"other collection", "short", time.Minute},
		}
		for _, p := range puts {
			if err := s.Put(t.Context(), p.collection, p.key, json.RawMessage(`{}`), p.ttl); err != nil {
				t.Fatal(err)
			}
		}
		// Files Cull must skip: one that is not an entry, one that is not
		// JSON by name, a directory with a .json name, and a file in the
		// root rather than a collection.
		writeFile(t, filepath.Join(dir, "c", "garbage.json"), "{")
		writeFile(t, filepath.Join(dir, "c", "notes.txt"), "")
		writeFile(t, filepath.Join(dir, "c", "dir.json", "inside"), "")
		writeFile(t, filepath.Join(dir, "root.json"), `{"value": {}, "expires_at": "2000-01-01T00:00:00+00:00"}`)
		time.Sleep(time.Minute)

		if err := s.Cull(t.Context()); err != nil {
			t.Fatal(err)
		}

		want := []string{"S_other_collection-5826ebc1/", "c/dir.json/inside", "c/forever.json", "c/garbage.json", "c/long.json", "c/notes.txt", "root.json"}
		if got := filesAndEmptyDirs(t, dir); !slices.Equal(got, want) {
			t.Errorf("after Cull the tree holds %q\nwant %q", got, want)
		}
	})
}

// filesAndEmptyDirs lists the regular files in dir, and its empty
// directories with a trailing slash.
func filesAndEmptyDirs(t *testing.T, dir string) []string {
	t.Helper()
	fsys := os.DirFS(dir)
	var paths []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		entries, _ := fs.ReadDir(fsys, path)
		switch {
		case d.Type().IsRegular() && path != ".fastmcp-put-if-absent.lock":
			paths = append(paths, path)
		case d.IsDir() && path != "." && len(entries) == 0:
			paths = append(paths, path+"/")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestCullStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	s := open(t)
	if err := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := s.Cull(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}
