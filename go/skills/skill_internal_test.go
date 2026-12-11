package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rootWithLinks returns a root holding a regular file, a folder, and a
// link to a file outside the root, opened as an os.Root.
func rootWithLinks(t *testing.T) *os.Root {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "secret")
	dir := t.TempDir()
	for name, err := range map[string]error{
		"regular": os.WriteFile(filepath.Join(dir, "regular"), []byte("ok"), 0o600),
		"folder":  os.Mkdir(filepath.Join(dir, "folder"), 0o700),
		"secret":  os.WriteFile(outside, []byte("secret"), 0o600),
	} {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestAFileReadThroughARootStaysInsideIt(t *testing.T) {
	t.Parallel()
	root := rootWithLinks(t)
	cases := map[string]string{
		"regular": "",
		"link":    "escapes",
		"folder":  "not a regular file",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			data, err := readAtMost(root.FS(), name, 100)

			if want == "" && (err != nil || string(data) != "ok") || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Fatalf("got %q, %v", data, err)
			}
		})
	}
}

func TestFromDirReadsNothingOutsideTheSkillFolder(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	sibling := filepath.Join(parent, "sibling")
	skill := filepath.Join(parent, "review")
	for name, err := range map[string]error{
		"sibling": os.Mkdir(sibling, 0o700),
		"file":    os.WriteFile(filepath.Join(sibling, "secret"), []byte("secret"), 0o600),
		"skill":   os.Mkdir(skill, 0o700),
	} {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := os.Symlink(filepath.Join("..", "sibling", "secret"), filepath.Join(skill, "link")); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}
	fsys, closeRoot, err := dirFS(skill)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeRoot)

	data, err := readAtMost(fsys, "link", 100)

	if err == nil {
		t.Fatalf("read %q through a link to a sibling folder", data)
	}
}
