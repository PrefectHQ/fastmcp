package skills_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// interopFiles are the Python interop fixtures: a SKILL.md with a
// byte-order mark and CRLF line endings, a filename with a space, a binary
// file, and a filename that url.PathEscape would leave unescaped.
func interopFiles() map[string][]byte {
	return map[string][]byte{
		"SKILL.md":     []byte("\ufeff---\r\nname: review\r\ndescription: Review code.\r\n---\r\n\r\nRead guide one.md.\r\n"),
		"guide one.md": []byte("Use tests.\r\n"),
		"data.bin":     {0, 255, 13, 10},
		"a+b.md":       []byte("café \U0001F600\n"),
	}
}

func interopFS() fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, data := range interopFiles() {
		fsys["skills/review/"+name] = &fstest.MapFile{Data: data}
	}
	return fsys
}

func interopSkill(t *testing.T) *skills.Skill {
	t.Helper()
	s, err := skills.FromFS(interopFS(), "skills/review")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The digests, sizes, and URIs are the ones Python FastMCP's to_mcp_skill
// returns for the same files.
func TestEntryMatchesPython(t *testing.T) {
	t.Parallel()
	got := interopSkill(t).Entry()
	want := skills.Entry{
		URI:         "skill://review/SKILL.md",
		Frontmatter: map[string]any{"name": "review", "description": "Review code."},
		Resources: []skills.Resource{
			{URI: "skill://review/SKILL.md", Digest: "sha256:5120721bde5d028c337eb026bacd62223f92c41c7b953f01b7fff727365c1f25", Size: 76},
			{URI: "skill://review/a%2Bb.md", Digest: "sha256:b2c137d874d77bc5faffc017c29a89cb8d15b027d5afe794c513b0c0b51a72fb", Size: 11},
			{URI: "skill://review/data.bin", Digest: "sha256:e9489f37fb3051e9efa1dc916004d7274e7b63975e3209708947267f2393a9be", Size: 4},
			{URI: "skill://review/guide%20one.md", Digest: "sha256:191ae36d559fdc559a3a5bab9f50046323ccbeb172433791f0ee961d7c004495", Size: 12},
		},
	}
	if !equalJSON(t, got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// The expected bytes are Python's json.dumps(..., indent=2) of the same
// manifest.
func TestManifestMatchesPython(t *testing.T) {
	t.Parallel()
	want := "{\n  \"skill\": \"review\",\n  \"files\": [\n" +
		"    {\n      \"path\": \"SKILL.md\",\n      \"size\": 76,\n      \"hash\": \"sha256:5120721bde5d028c337eb026bacd62223f92c41c7b953f01b7fff727365c1f25\"\n    },\n" +
		"    {\n      \"path\": \"a+b.md\",\n      \"size\": 11,\n      \"hash\": \"sha256:b2c137d874d77bc5faffc017c29a89cb8d15b027d5afe794c513b0c0b51a72fb\"\n    },\n" +
		"    {\n      \"path\": \"data.bin\",\n      \"size\": 4,\n      \"hash\": \"sha256:e9489f37fb3051e9efa1dc916004d7274e7b63975e3209708947267f2393a9be\"\n    },\n" +
		"    {\n      \"path\": \"guide one.md\",\n      \"size\": 12,\n      \"hash\": \"sha256:191ae36d559fdc559a3a5bab9f50046323ccbeb172433791f0ee961d7c004495\"\n    }\n  ]\n}"
	if got := string(interopSkill(t).Manifest()); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// Python's json.dumps escapes every character outside printable ASCII.
func TestManifestEscapesPathsAsPython(t *testing.T) {
	t.Parallel()
	s, err := skills.New("review", "Review code.", "", map[string][]byte{
		"é \U0001F600 \"q\" \n\r\t\b\f\x01\x7f.md": nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `"path": "\u00e9 \ud83d\ude00 \"q\" \n\r\t\b\f\u0001\u007f.md"`
	if got := string(s.Manifest()); !strings.Contains(got, want) {
		t.Fatalf("got\n%s\nwant it to contain\n%s", got, want)
	}
}

func TestNewWritesSKILLMD(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ description, want string }{
		// Python FastMCP writes the same bytes for this skill.
		"plain":          {"Review code.", "---\nname: review\ndescription: Review code.\n---\nBody\n"},
		"YAML 1.1 int":   {"1:30", "---\nname: review\ndescription: \"1:30\"\n---\nBody\n"},
		"backslash":      {`C:\path`, "---\nname: review\ndescription: \"C:\\\\path\"\n---\nBody\n"},
		"YAML indicator": {"- a: b # c", "---\nname: review\ndescription: \"- a: b # c\"\n---\nBody\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := skills.New("review", tc.description, "Body\n", nil)
			if err != nil {
				t.Fatal(err)
			}
			files := maps.Collect(s.Files())
			if got := string(files["SKILL.md"]); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if got := s.Entry().Frontmatter["description"]; got != tc.description {
				t.Fatalf("description read back as %q", got)
			}
		})
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		name  string
		files map[string][]byte
		want  string
	}{
		"bad name":             {"Review", nil, "name must be 1-64"},
		"SKILL.md in files":    {"review", map[string][]byte{"SKILL.md": nil}, "pass SKILL.md content as instructions"},
		"empty path":           {"review", map[string][]byte{"": nil}, "skill file paths must be non-empty strings"},
		"absolute path":        {"review", map[string][]byte{"/etc/passwd": nil}, "skill file path must be relative POSIX"},
		"drive":                {"review", map[string][]byte{"C:x": nil}, "skill file path must be relative POSIX"},
		"backslash":            {"review", map[string][]byte{`a\b`: nil}, "skill file path must be relative POSIX"},
		"NUL":                  {"review", map[string][]byte{"a\x00b": nil}, "skill file path must be relative POSIX"},
		"not UTF-8":            {"review", map[string][]byte{"a\xffb": nil}, "skill file path must be relative POSIX"},
		"dot segment":          {"review", map[string][]byte{"a/./b": nil}, "skill file path contains an invalid segment"},
		"dot-dot segment":      {"review", map[string][]byte{"../b": nil}, "skill file path contains an invalid segment"},
		"empty segment":        {"review", map[string][]byte{"a//b": nil}, "skill file path contains an invalid segment"},
		"trailing slash":       {"review", map[string][]byte{"a/": nil}, "skill file path contains an invalid segment"},
		"file is a directory":  {"review", map[string][]byte{"a": nil, "a/b": nil}, `skill file is also used as a directory: "a/b"`},
		"a _manifest file":     {"review", map[string][]byte{"_manifest": nil}, "a skill file cannot be named _manifest"},
		"too many files":       {"review", manyFiles(512), "a skill may contain at most 512 files"},
		"too many bytes":       {"review", map[string][]byte{"big": make([]byte, 16*1024*1024)}, "a skill may contain at most 16777216 bytes"},
		"too many bytes total": {"review", map[string][]byte{"a": make([]byte, 8*1024*1024), "b": make([]byte, 8*1024*1024)}, "a skill may contain at most 16777216 bytes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := skills.New(tc.name, "Review code.", "", tc.files)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// manyFiles returns n supporting files, which with SKILL.md is n+1 files.
func manyFiles(n int) map[string][]byte {
	files := make(map[string][]byte, n)
	for i := range n {
		files["f"+strings.Repeat("x", i)] = nil
	}
	return files
}

func TestNewAcceptsTheLimits(t *testing.T) {
	t.Parallel()
	s, err := skills.New("review", "Review code.", "", manyFiles(511))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(maps.Collect(s.Files())); n != 512 {
		t.Fatalf("got %d files", n)
	}
}

func TestFilesAreCopies(t *testing.T) {
	t.Parallel()
	s := interopSkill(t)
	for _, data := range s.Files() {
		data[0] = 'X'
	}
	entry := s.Entry()
	entry.Frontmatter["name"] = "changed"
	if !equalJSON(t, s.Entry(), interopSkill(t).Entry()) {
		t.Fatal("changing returned values changed the skill")
	}
}

func TestFilesStopsEarly(t *testing.T) {
	t.Parallel()
	var paths []string
	for p := range interopSkill(t).Files() {
		paths = append(paths, p)
		break
	}
	if len(paths) != 1 || paths[0] != "SKILL.md" {
		t.Fatalf("got %v", paths)
	}
}

func TestMust(t *testing.T) {
	t.Parallel()
	s := interopSkill(t)
	if skills.Must(s, nil) != s {
		t.Fatal("Must did not return the skill")
	}
}

func TestMustPanics(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	defer func() {
		if err, _ := recover().(error); !errors.Is(err, boom) {
			t.Fatalf("recovered %v", err)
		}
	}()
	skills.Must(nil, boom)
}

// failFS fails to open one named file and hides every optional interface of
// the file system it wraps, so every read goes through Open.
type failFS struct {
	fsys fs.FS
	name string
}

var errFail = errors.New("open failed")

func (f failFS) Open(name string) (fs.File, error) {
	if name == f.name {
		return nil, errFail
	}
	return f.fsys.Open(name)
}

// An unlistableFS permits stat on the skill root but refuses to list it.
type unlistableFS struct{ fstest.MapFS }

func (unlistableFS) ReadDir(string) ([]fs.DirEntry, error) {
	return nil, fs.ErrPermission
}

func TestFromFSErrors(t *testing.T) {
	t.Parallel()
	valid := fstest.MapFS{
		"review/SKILL.md": {Data: skillMD("")},
	}
	with := func(name string, file *fstest.MapFile) fstest.MapFS {
		fsys := maps.Clone(valid)
		fsys[name] = file
		return fsys
	}
	cases := map[string]struct {
		fsys fs.FS
		dir  string
		want string
	}{
		"missing":        {valid, "other", "file does not exist"},
		"root is a file": {valid, "review/SKILL.md", "skill root must be a directory"},
		"root is a symlink": {
			with("link", &fstest.MapFile{Data: []byte("review"), Mode: fs.ModeSymlink}), "link",
			"skill root must be a directory",
		},
		"symlink":         {with("review/link", &fstest.MapFile{Data: []byte("SKILL.md"), Mode: fs.ModeSymlink}), "review", "skill contains a symlink: link"},
		"device":          {with("review/sub/dev", &fstest.MapFile{Mode: fs.ModeDevice}), "review", "skill contains a non-regular file: sub/dev"},
		"unreadable":      {failFS{with("review/notes.md", &fstest.MapFile{}), "review/notes.md"}, "review", "open failed"},
		"unlistable root": {unlistableFS{valid}, "review", "permission denied"},
		"unlistable":      {failFS{with("review/sub/notes.md", &fstest.MapFile{}), "review/sub"}, "review", "open failed"},
		"too large":       {with("review/big", &fstest.MapFile{Data: make([]byte, 16*1024*1024)}), "review", "a skill may contain at most 16777216 bytes"},
		"no SKILL.md":     {fstest.MapFS{"review/notes.md": {}}, "review", "a skill must contain SKILL.md"},
		"wrong folder": {
			fstest.MapFS{"other/SKILL.md": {Data: skillMD("")}},
			"other",
			`skill folder "other" must match its SKILL.md name "review"`,
		},
		"root of the file system": {fstest.MapFS{"SKILL.md": {Data: skillMD("")}}, ".", `skill folder "." must match`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := skills.FromFS(tc.fsys, tc.dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestFromFSReadsNestedFiles(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"review/SKILL.md":         {Data: skillMD("")},
		"review/refs/deep/one.md": {Data: []byte("one")},
	}
	s, err := skills.FromFS(fsys, "review")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(maps.Collect(s.Files())["refs/deep/one.md"]); got != "one" {
		t.Fatalf("got %q", got)
	}
}

func TestWriteDirThenFromDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "parent", "review")
	want := interopSkill(t)
	if err := want.WriteDir(dir); err != nil {
		t.Fatal(err)
	}
	got, err := skills.FromDir(dir + string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Manifest()) != string(want.Manifest()) {
		t.Fatalf("got\n%s\nwant\n%s", got.Manifest(), want.Manifest())
	}
}

func TestFromDirFailsOnAMissingOrEmptyFolder(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	if err := os.Mkdir(filepath.Join(parent, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing": filepath.Join(parent, "missing", "review"),
		"empty":   filepath.Join(parent, "empty"),
	}
	for name, dir := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := skills.FromDir(dir)

			if err == nil {
				t.Fatal("read a skill")
			}
		})
	}
}

func TestFromDirRefusesALinkedOrMisnamedFolder(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	if err := interopSkill(t).WriteDir(filepath.Join(parent, "review")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(parent, "review"), filepath.Join(parent, "renamed")); err != nil {
		t.Fatal(err)
	}
	link(t, "renamed", filepath.Join(parent, "review"))
	cases := map[string]string{
		"review":  "skill root must be a directory, not a symlink",
		"renamed": `skill folder "renamed" must match its SKILL.md name "review"`,
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := skills.FromDir(filepath.Join(parent, name))

			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v, want %q", err, want)
			}
		})
	}
}

func TestWriteDirRejectsAFolderNamedForAnotherSkill(t *testing.T) {
	t.Parallel()

	err := interopSkill(t).WriteDir(filepath.Join(t.TempDir(), "other"))

	want := `skill folder "other" must match the skill's name "review"`
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestWriteDirErrors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(root, "review")
	if err := os.Mkdir(existing, 0o750); err != nil {
		t.Fatal(err)
	}
	// The cases match sentinel errors, not error text, because the text
	// comes from the OS. On Windows, syscall.ENOTDIR is the
	// ERROR_PATH_NOT_FOUND that a path through a file gives, and
	// fs.ErrExist matches ERROR_ALREADY_EXISTS.
	cases := map[string]struct {
		path string
		want error
	}{
		"parent is a file":   {filepath.Join(file, "review"), syscall.ENOTDIR},
		"destination exists": {existing, fs.ErrExist},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := interopSkill(t).WriteDir(tc.path)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want an error matching %v", err, tc.want)
			}
		})
	}
}
