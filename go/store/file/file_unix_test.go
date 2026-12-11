//go:build unix

package file_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/file"
)

// These tests change permissions and make symbolic links, which mean the
// same thing on every Unix system. They assume the tests do not run as
// root, which ignores permissions.

// chmod sets the mode of name and restores 0700 when the test ends, so
// t.TempDir can remove it.
func chmod(t *testing.T, name string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(name, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(name, 0o700) }) //nolint:gosec // a directory, which needs its execute bit
}

func TestNewFailsOnADirectoryItCannotOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	chmod(t, dir, 0)

	if _, err := file.New(dir); err == nil {
		t.Error("New opened a directory without permission")
	}
}

func TestPutFailsInACollectionItCannotWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openAt(t, dir)
	if err := os.Mkdir(filepath.Join(dir, "c"), 0o700); err != nil {
		t.Fatal(err)
	}
	chmod(t, filepath.Join(dir, "c"), 0o500)

	if err := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry); err == nil {
		t.Error("Put wrote to a read-only directory")
	}
	if _, err := s.PutIfAbsent(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry); err == nil {
		t.Error("PutIfAbsent wrote to a read-only directory")
	}
}

func TestDeleteFailsInACollectionItCannotWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openAt(t, dir)
	if err := s.Put(t.Context(), "c", "k", json.RawMessage(`{}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}
	chmod(t, filepath.Join(dir, "c"), 0o500)

	removed, err := s.Delete(t.Context(), "c", "k")
	_, ok, getErr := s.Get(t.Context(), "c", "k")

	if removed || err == nil || !ok || getErr != nil {
		t.Errorf("Delete: %v, %v; Get then found it: %v, %v", removed, err, ok, getErr)
	}
}

func TestCullFailsWhenItCannotListTheRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openAt(t, dir)
	chmod(t, dir, 0o300)

	if err := s.Cull(t.Context()); err == nil {
		t.Error("Cull listed a directory without permission")
	}
}

func TestLinksOutOfTheRootAreNotFollowed(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	expired := `{"value": {"secret": 1}, "expires_at": "2000-01-01T00:00:00+00:00"}`
	writeFile(t, filepath.Join(outside, "k.json"), expired)
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "c")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "k.json"), filepath.Join(dir, "d", "k.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "d", "dangling.json")); err != nil {
		t.Fatal(err)
	}
	s := openAt(t, dir)

	_, _, getErr := s.Get(t.Context(), "c", "k")
	cullErr := s.Cull(t.Context())

	if getErr == nil || cullErr != nil || !slices.Equal(files(t, os.DirFS(outside)), []string{"k.json"}) {
		t.Errorf("Get through a link: %v; Cull: %v; outside the root: %q", getErr, cullErr, files(t, os.DirFS(outside)))
	}
}
