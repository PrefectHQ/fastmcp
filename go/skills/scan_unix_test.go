//go:build unix

package skills_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// This test changes permissions, which means the same thing on every Unix
// system. It assumes the tests do not run as root, which ignores them.

func TestScanFailsOnASkillFolderItCannotOpen(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := skills.Must(skills.New("locked", "A locked skill.", "", nil)).WriteDir(locked); err != nil {
		t.Fatal(err)
	}
	// Execute without read: SKILL.md is found, but the folder cannot be
	// listed.
	if err := os.Chmod(locked, 0o100); err != nil { //nolint:gosec // a directory, searchable but not readable
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // a directory, which needs its execute bit

	_, err := skills.Scan(root)

	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("got %v", err)
	}
}
