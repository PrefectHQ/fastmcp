// Package file stores key-value entries as files in a directory tree, in
// the layout Python FastMCP's file store uses, so either can read a tree
// the other wrote. Go writers coordinate through .fastmcp-put-if-absent.lock in the
// root. Use a local filesystem with atomic renames and file locks, and
// keep Python writers off the tree while Go is writing.
//
// A [Store] keeps each collection in a directory under its root and each
// key in a JSON file in that directory:
//
//	<root>/<collection>/<key>.json
//
// Collection and key names are sanitized as py-key-value's
// FileTreeV1CollectionSanitizationStrategy and
// FileTreeV1KeySanitizationStrategy do: a name of letters, digits, and
// underscores is used as it is, and any other name gets an "S_" prefix,
// underscores in place of the other characters, and a hash of the name.
// Each file holds the entry document that [store.Entry] reads and writes.
//
// Python writes a "<collection>-info.json" file in the root for each
// collection. This package neither reads nor writes those files; Python
// writes its own when it first uses a collection.
//
// Expired entries read as missing, but their files stay until [Store.Cull]
// or [Store.Delete] removes them. All file access goes through an
// [os.Root], so no name, and no symbolic link in the tree, reaches a file
// outside the root.
package file

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// Store is a [store.Store] that keeps entries in files under one
// directory. It is safe for concurrent use, and several processes can
// share a directory: a write replaces a file in one rename, and a delete
// takes the file away from its key in one rename, so at most one deleter
// sees true, and only for an entry that had not expired.
type Store struct {
	root   *os.Root
	keyMax int
}

var _ store.Store = (*Store)(nil)

// New returns a store rooted at dir, creating the directory, with
// permission 0700, if it does not exist. Close the store when done with
// it.
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("store/file: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("store/file: %w", err)
	}
	return &Store{root: root, keyMax: maxKeyLength(dir, runtime.GOOS)}, nil
}

// Close releases the store's handle on its directory.
func (s *Store) Close() error {
	return s.root.Close()
}

// path returns the file for key in collection, relative to the root. A
// collection name must not be empty, which would put its keys in the root,
// and must not start with "S_" or "H_", which Python reserves for names it
// has sanitized.
func (s *Store) path(collection, key string) (string, error) {
	if collection == "" || strings.HasPrefix(collection, "S_") || strings.HasPrefix(collection, "H_") {
		return "", fmt.Errorf("store/file: the collection name %q is empty or starts with S_ or H_", collection)
	}
	return path.Join(sanitize(collection, maxCollectionLength), sanitize(key, s.keyMax)+".json"), nil
}

// Get returns the value under collection and key, and false when there is
// none or it has expired. A file that does not hold an entry document is
// an error.
func (s *Store) Get(_ context.Context, collection, key string) (json.RawMessage, bool, error) {
	p, err := s.path(collection, key)
	if err != nil {
		return nil, false, err
	}
	data, err := s.root.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("store/file: %w", err)
	}
	var e store.Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, false, fmt.Errorf("store/file: %s: %w", p, err)
	}
	if e.Expired(time.Now()) {
		return nil, false, nil
	}
	return e.Value, true, nil
}

// Put writes value to the file for collection and key. It writes a
// temporary file in the same directory, syncs it, and renames it over the
// old one, so a reader sees the old entry or the new one, never part of
// either.
func (s *Store) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	_, err := s.put(ctx, collection, key, value, ttl, always)
	return err
}

// PutIfAbsent writes value only when the key is missing or expired.
func (s *Store) PutIfAbsent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	return s.put(ctx, collection, key, value, ttl, ifAbsent)
}

// PutIfPresent writes value only while the key is live.
func (s *Store) PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	return s.put(ctx, collection, key, value, ttl, ifPresent)
}

type condition int

const (
	always condition = iota
	ifAbsent
	ifPresent
)

func (s *Store) put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration, when condition) (bool, error) {
	p, err := s.path(collection, key)
	if err != nil {
		return false, err
	}
	lock, err := s.lock(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	e, err := store.NewEntry(value, ttl)
	if err != nil {
		return false, err
	}
	if when != always {
		_, live, readErr := s.Get(ctx, collection, key)
		if readErr != nil || live != (when == ifPresent) {
			return false, readErr
		}
	}
	data, _ := json.Marshal(e) // An Entry from NewEntry always encodes.
	if err = s.root.MkdirAll(path.Dir(p), 0o700); err != nil {
		return false, wrapError(err)
	}
	err = s.writeAtomic(p, data)
	return err == nil, wrapError(err)
}

// wrapError prefixes err with the package name, and returns nil for nil.
func wrapError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("store/file: %w", err)
}

// tempName returns a name for a file of this call's own in the directory
// of name. Readers and Cull skip it: its name ends in ".tmp", as Python's
// temporary files do, not ".json".
func tempName(name string) string {
	return path.Join(path.Dir(name), "tmp"+rand.Text()+".tmp")
}

// writeAtomic writes data to name through a temporary file in the same
// directory.
func (s *Store) writeAtomic(name string, data []byte) error {
	tmp := tempName(name)
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = s.root.Rename(tmp, name)
	}
	if err != nil {
		_ = s.root.Remove(tmp)
	}
	return err
}

// Delete removes the file for collection and key, and reports whether
// this call removed an entry that had not expired. It first renames the
// file to a name of its own, so of several callers deleting at once only
// one gets the file, and a Put that lands after the rename stays. Only then
// does it read the file and remove it, so the entry cannot expire or be
// replaced between the check and the removal.
//
// Python's file store reports true for any file it unlinks, including an
// expired entry Cull has not removed yet; this store reports false for it,
// as the memory and Redis stores do. A file that does not hold an entry
// document is removed and counts as expired. Something under the key that
// cannot be read, such as a directory, is renamed back and is an error.
func (s *Store) Delete(ctx context.Context, collection, key string) (bool, error) {
	p, err := s.path(collection, key)
	if err != nil {
		return false, err
	}
	lock, err := s.lock(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	claimed := tempName(p)
	err = s.root.Rename(p, claimed)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store/file: %w", err)
	}
	data, err := s.root.ReadFile(claimed)
	if err != nil {
		return false, fmt.Errorf("store/file: %w", errors.Join(err, s.root.Rename(claimed, p)))
	}
	removeErr := s.root.Remove(claimed)
	var e store.Entry
	live := json.Unmarshal(data, &e) == nil && !e.Expired(time.Now())
	return live && removeErr == nil, wrapError(removeErr)
}

// Cull removes the files of expired entries, in every collection directory
// under the root, including collections this store has not used. Like
// Python's cull, it skips files it cannot read or parse, and it leaves a
// file alone when a write replaced it after Cull read it. It returns an
// error only when it cannot list the root, or ctx ends.
func (s *Store) Cull(ctx context.Context) error {
	fsys := s.root.FS()
	dirs, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return fmt.Errorf("store/file: %w", err)
	}
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		// ReadDir fails on a file, and on a link that leaves the root.
		files, _ := fs.ReadDir(fsys, dir.Name())
		for _, f := range files {
			if path.Ext(f.Name()) == ".json" {
				s.cullFile(ctx, path.Join(dir.Name(), f.Name()))
			}
		}
	}
	return nil
}

// cullFile removes name if it holds an expired entry and has not changed
// since it was read. Like Python, it compares the file's identity, which
// is its inode on Unix and its file ID on Windows, and its modification
// time: a Put replaces the file with a new one, which can have the same
// size and, within one clock tick, the same modification time.
func (s *Store) cullFile(ctx context.Context, name string) {
	before, err := s.root.Stat(name)
	if err != nil {
		return
	}
	data, err := s.root.ReadFile(name)
	if err != nil {
		return
	}
	var e store.Entry
	if json.Unmarshal(data, &e) != nil || !e.Expired(time.Now()) {
		return
	}
	lock, err := s.lock(ctx)
	if err != nil {
		return
	}
	defer func() { _ = lock.Close() }()
	after, err := s.root.Stat(name)
	if err == nil && unchanged(before, after) {
		_ = s.root.Remove(name)
	}
}

// unchanged reports whether before and after describe the same file, not
// modified between them.
func unchanged(before, after fs.FileInfo) bool {
	return os.SameFile(before, after) && after.ModTime().Equal(before.ModTime())
}
