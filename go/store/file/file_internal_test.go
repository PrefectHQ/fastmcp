package file

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// statWith writes data to a new file in dir, sets its modification time to
// mtime, and returns its FileInfo.
func statWith(t *testing.T, dir, name, data string, mtime time.Time) fs.FileInfo {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// TestUnchangedTellsAReplacementFromTheOriginal covers a Put that replaces
// a file Cull has read with one of the same size and modification time,
// which happens when both writes land in one clock tick.
func TestUnchangedTellsAReplacementFromTheOriginal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tick := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	original := statWith(t, dir, "a", "{}", tick)
	cases := []struct {
		name  string
		after fs.FileInfo
		want  bool
	}{
		{"the same file", original, true},
		{"another file of the same size and time", statWith(t, dir, "b", "{}", tick), false},
		{"the same file modified", statWith(t, dir, "a", "{}", tick.Add(time.Second)), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := unchanged(original, c.after); got != c.want {
				t.Errorf("unchanged = %v, want %v", got, c.want)
			}
		})
	}
}
