package skills_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// tree writes files, keyed by slash-separated path, below a new directory
// and returns the directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func skillFile(name string) string {
	return "---\nname: " + name + "\ndescription: The " + name + " skill.\n---\nBody\n"
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}
}

func scanned(t *testing.T, roots ...string) []string {
	t.Helper()
	found, err := skills.Scan(roots...)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(found))
}

func TestScanFindsSkillsAtTheirPaths(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"review/SKILL.md":           skillFile("review"),
		"review/refs/deep/notes.md": "notes",
		"ops/deploy/SKILL.md":       skillFile("deploy"),
		"ops/readme.txt":            "not a skill",
		"loose.txt":                 "not a folder",
	})

	got := scanned(t, root)

	if want := []string{"ops/deploy", "review"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestScanSkipsHiddenAndNestedFolders(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		".git/review/SKILL.md":   skillFile("review"),
		"outer/SKILL.md":         skillFile("outer"),
		"outer/inner/SKILL.md":   "not read: a subfolder of a skill belongs to it",
		"deep/inner/SKILL.md":    skillFile("inner"),
		"deep/inner/sub/x/y.txt": "y",
	})

	got := scanned(t, root)

	if want := []string{"deep/inner", "outer"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestScanFirstRootWinsADuplicatePath(t *testing.T) {
	t.Parallel()
	first := tree(t, map[string]string{"review/SKILL.md": "---\nname: review\ndescription: First.\n---\n"})
	second := tree(t, map[string]string{
		"review/SKILL.md": "---\nname: review\ndescription: Second.\n---\n",
		"other/SKILL.md":  skillFile("other"),
	})

	found, err := skills.Scan(first, second)
	if err != nil {
		t.Fatal(err)
	}

	if got := found["review"].Entry().Frontmatter["description"]; got != "First." || len(found) != 2 {
		t.Fatalf("got %v in %d skills", got, len(found))
	}
}

func TestScanSkipsASkillNestedInAnotherRootsSkill(t *testing.T) {
	t.Parallel()
	first := tree(t, map[string]string{"ops/SKILL.md": skillFile("ops")})
	second := tree(t, map[string]string{"ops/deploy/SKILL.md": skillFile("deploy")})

	if got, want := scanned(t, first, second), []string{"ops"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestScanIgnoresRootsThatHoldNoSkills(t *testing.T) {
	t.Parallel()
	file := tree(t, map[string]string{"file": "x"})

	got := scanned(t, filepath.Join(file, "missing"), filepath.Join(file, "file"), t.TempDir())

	if len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestScanFollowsALinkToASkillFolder(t *testing.T) {
	t.Parallel()
	elsewhere := tree(t, map[string]string{"real/SKILL.md": skillFile("alias")})
	root := t.TempDir()
	link(t, filepath.Join(elsewhere, "real"), filepath.Join(root, "alias"))

	got := scanned(t, root)

	if want := []string{"alias"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestScanDoesNotFollowALinkToAFolderOfSkills(t *testing.T) {
	t.Parallel()
	elsewhere := tree(t, map[string]string{"review/SKILL.md": skillFile("review")})
	root := t.TempDir()
	link(t, elsewhere, filepath.Join(root, "group"))
	link(t, filepath.Join(root, "missing"), filepath.Join(root, "dangling"))

	if got := scanned(t, root); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestScanReportsErrorsInDepthFirstOrder(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"a/z/SKILL.md":    "invalid",
		"a-next/SKILL.md": "invalid",
	})
	_, err := skills.Scan(root)
	if err == nil {
		t.Fatal("expected invalid folders")
	}
	first := strings.Index(err.Error(), filepath.Join(root, "a", "z"))
	second := strings.Index(err.Error(), filepath.Join(root, "a-next"))
	if first < 0 || second <= first {
		t.Fatalf("expected a/z before a-next, got %v", err)
	}
}

func TestScanNamesEveryInvalidFolder(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"good/SKILL.md":      skillFile("good"),
		"misnamed/SKILL.md":  skillFile("another"),
		"no-name/SKILL.md":   "no frontmatter",
		"with-link/SKILL.md": skillFile("with-link"),
	})
	link(t, filepath.Join(root, "good"), filepath.Join(root, "with-link", "inside"))

	_, err := skills.Scan(root)

	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{
		"3 skill folder(s) are not valid Agent Skills",
		filepath.Join(root, "misnamed") + `: folder name must match its SKILL.md name "another"`,
		filepath.Join(root, "no-name") + ":",
		filepath.Join(root, "with-link") + ": skill contains a symlink: inside",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestEntryAtServesTheSkillAtAPath(t *testing.T) {
	t.Parallel()

	got := skills.Must(skills.New("deploy", "Deploy it.", "Body", map[string][]byte{"a b.md": nil})).EntryAt("ops/deploy")

	if got.URI != "skill://ops/deploy/SKILL.md" || got.Resources[0].URI != "skill://ops/deploy/SKILL.md" ||
		got.Resources[1].URI != "skill://ops/deploy/a%20b.md" {
		t.Fatalf("got %+v", got)
	}
}
