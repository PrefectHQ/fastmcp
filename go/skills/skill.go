// Package skills holds Agent Skills, a SKILL.md file and the files beside
// it, as immutable values that a FastMCP server serves under the
// io.modelcontextprotocol/skills extension and a client reads back.
//
// The validation rules, file URIs, digests, and the _manifest resource
// match Python FastMCP, so skills move between Go, Python, and TypeScript
// peers byte for byte.
package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Skill is a SKILL.md and its supporting files. A Skill never changes after
// it is built, and every accessor returns a copy.
type Skill struct {
	name        string
	frontmatter map[string]any
	paths       []string
	files       map[string][]byte
	digests     map[string]string
}

// New builds a skill from its name, description, and SKILL.md body, plus
// supporting files keyed by relative path. New writes the SKILL.md itself,
// so files must not contain one, nor a top-level [ManifestFile], whose URI
// serves the skill's manifest.
func New(name, description, instructions string, files map[string][]byte) (*Skill, error) {
	if err := validateFrontmatter(map[string]any{"name": name, "description": description}); err != nil {
		return nil, err
	}
	if _, ok := files["SKILL.md"]; ok {
		return nil, errors.New("pass SKILL.md content as instructions")
	}
	all := make(map[string][]byte, len(files)+1)
	maps.Copy(all, files)
	all["SKILL.md"] = []byte("---\nname: " + yamlString(name) + "\ndescription: " + yamlString(description) + "\n---\n" + instructions)
	return fromFiles(all)
}

var plainYAMLPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9 _.,;()/+-]*[A-Za-z0-9_.,;()/+-])?$`)

// yamlString writes s as a plain YAML scalar when that reads back as the
// same string, and as a double-quoted scalar otherwise. A JSON string is a
// valid YAML double-quoted scalar.
func yamlString(s string) string {
	if plainYAMLPattern.MatchString(s) && resolvePlain(s) == "!!str" {
		return s
	}
	return pythonJSONString(s)
}

func fromFiles(files map[string][]byte) (*Skill, error) {
	paths, err := validateFiles(files)
	if err != nil {
		return nil, err
	}
	frontmatter, err := parseFrontmatter(files["SKILL.md"])
	if err != nil {
		return nil, err
	}
	name, _ := frontmatter["name"].(string)
	s := &Skill{
		name:        name,
		frontmatter: frontmatter,
		paths:       paths,
		files:       make(map[string][]byte, len(files)),
		digests:     make(map[string]string, len(files)),
	}
	for _, p := range paths {
		s.files[p] = slices.Clone(files[p])
		sum := sha256.Sum256(files[p])
		s.digests[p] = "sha256:" + hex.EncodeToString(sum[:])
	}
	return s, nil
}

// FromFS reads the skill in directory dir of fsys, such as an embed.FS. The
// directory's name must equal the name in its SKILL.md. Symbolic links and
// other files that are not regular are errors, so a skill never reaches
// outside its directory.
func FromFS(fsys fs.FS, dir string) (*Skill, error) {
	s, err := readTree(fsys, dir)
	if err != nil {
		return nil, err
	}
	if folder := path.Base(dir); folder != s.name {
		return nil, fmt.Errorf("skill folder %q must match its SKILL.md name %q", folder, s.name)
	}
	return s, nil
}

// readTree reads the skill in directory dir of fsys without comparing the
// directory's name with the skill's, for callers that name the folder
// themselves, such as [Scan] reading through a symbolic link.
func readTree(fsys fs.FS, dir string) (*Skill, error) {
	info, err := fs.Lstat(fsys, dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("skill root must be a directory, not a symlink")
	}
	files := map[string][]byte{}
	var total int64
	var pending folderStack
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	pending.push(dir, entries)
	for len(pending) > 0 {
		parent, d := pending.next()
		name := path.Join(parent, d.Name())
		if d.IsDir() {
			entries, err := fs.ReadDir(fsys, name)
			if err != nil {
				return nil, err
			}
			pending.push(name, entries)
			continue
		}
		rel := relativeTo(dir, name)
		if d.Type()&fs.ModeSymlink != 0 {
			return nil, errors.New("skill contains a symlink: " + rel)
		}
		if !d.Type().IsRegular() {
			return nil, errors.New("skill contains a non-regular file: " + rel)
		}
		// Reading one byte past the limit is enough to know it is exceeded,
		// so a huge file is never read whole.
		data, readErr := readAtMost(fsys, name, maxBytes-total+1)
		total += int64(len(data))
		files[rel] = data
		if err := errors.Join(readErr, validateLimits(0, total)); err != nil {
			return nil, err
		}
	}
	return fromFiles(files)
}

func relativeTo(dir, name string) string {
	if dir == "." {
		return name
	}
	return name[len(dir)+1:]
}

// readAtMost reads at most n bytes of the file name. It checks the file it
// opened, not only the entry the walk saw, so a file swapped for a folder
// or a device between the two is refused.
func readAtMost(fsys fs.FS, name string, n int64) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(err, errors.New("skill file is not a regular file: "+name))
	}
	return io.ReadAll(io.LimitReader(f, n))
}

// readRoot reads the skill in the folder dir through an [os.Root], which
// refuses any path or symbolic link that leads outside dir. The walk
// refuses the links it sees, and the root refuses one that replaces a file
// or folder after the walk saw it, so a skill never serves a file from
// outside its folder.
func readRoot(dir string) (*Skill, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return readTree(root.FS(), ".")
}

// FromDir reads the skill in the directory at path. The directory's name
// must equal the name in its SKILL.md, and the directory must not be a
// symbolic link. Its files are read through an [os.Root] at the
// directory, so no file outside it is read, even one swapped for a link
// while FromDir runs.
func FromDir(path string) (*Skill, error) {
	fsys, closeRoot, err := dirFS(path)
	if err != nil {
		return nil, err
	}
	defer closeRoot()
	s, err := readTree(fsys, ".")
	if err != nil {
		return nil, err
	}
	if folder := filepath.Base(filepath.Clean(path)); folder != s.name {
		return nil, fmt.Errorf("skill folder %q must match its SKILL.md name %q", folder, s.name)
	}
	return s, nil
}

// dirFS returns the files of the directory at path, through a root at the
// directory, and a function that closes the root. The root follows a link
// when it opens, so the directory is checked after: it must be the one
// at path, and not a link.
func dirFS(path string) (fs.FS, func(), error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(path)
	opened, statErr := root.Stat(".")
	if err != nil || statErr != nil || !info.IsDir() || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, nil, errors.Join(err, statErr, errors.New("skill root must be a directory, not a symlink"))
	}
	return root.FS(), func() { _ = root.Close() }, nil
}

// Must returns s, and panics when err is not nil. It is for skills built at
// program start, where an invalid skill is a programming error.
func Must(s *Skill, err error) *Skill {
	if err != nil {
		panic(err)
	}
	return s
}

// Name returns the skill's name from its frontmatter.
func (s *Skill) Name() string { return s.name }

// Files yields each file's relative path and a copy of its bytes, in path
// order. SKILL.md is one of the files.
func (s *Skill) Files() iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		for _, p := range s.paths {
			if !yield(p, slices.Clone(s.files[p])) {
				return
			}
		}
	}
}

// File returns a copy of the bytes of the file at the relative path, and
// false when the skill has no such file.
func (s *Skill) File(path string) ([]byte, bool) {
	content, ok := s.files[path]
	return slices.Clone(content), ok
}

// description returns the skill's description from its frontmatter.
func (s *Skill) description() string {
	description, _ := s.frontmatter["description"].(string)
	return description
}

// Entry returns the skill as skills/list and skills/get describe it when
// it is served at skill://<name>/.
func (s *Skill) Entry() Entry { return s.EntryAt(s.name) }

// EntryAt returns the skill as skills/list and skills/get describe it when
// it is served at skill://<skillPath>/, where the last segment of
// skillPath is the skill's name, as in "ops/deploy".
func (s *Skill) EntryAt(skillPath string) Entry {
	resources := make([]Resource, 0, len(s.paths))
	for _, p := range s.paths {
		resources = append(resources, Resource{
			URI:    FileURI(skillPath, p),
			Digest: s.digests[p],
			Size:   int64(len(s.files[p])),
		})
	}
	return Entry{
		URI:         FileURI(skillPath, "SKILL.md"),
		Frontmatter: copyMap(s.frontmatter),
		Resources:   resources,
	}
}

// Manifest returns the JSON of the skill's _manifest resource, byte for
// byte as Python FastMCP writes it. Python's client reads it when a server
// does not offer the skills extension.
func (s *Skill) Manifest() []byte {
	var b strings.Builder
	b.WriteString("{\n  \"skill\": " + pythonJSONString(s.name) + ",\n  \"files\": [")
	for i, p := range s.paths {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n    {\n      \"path\": " + pythonJSONString(p) +
			",\n      \"size\": " + strconv.Itoa(len(s.files[p])) +
			",\n      \"hash\": " + pythonJSONString(s.digests[p]) + "\n    }")
	}
	b.WriteString("\n  ]\n}")
	return []byte(b.String())
}

// WriteDir writes the skill's files into a new directory at path, creating
// its parents. The directory's name must equal the skill's name, so FromDir
// can read it back, and the directory must not exist yet.
func (s *Skill) WriteDir(path string) error {
	if folder := filepath.Base(path); folder != s.name {
		return fmt.Errorf("skill folder %q must match the skill's name %q", folder, s.name)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // skills are documents for other programs to read
		return err
	}
	if err := os.Mkdir(path, 0o755); err != nil { //nolint:gosec // skills are documents for other programs to read
		return err
	}
	var err error
	for _, p := range s.paths {
		target := filepath.Join(path, filepath.FromSlash(p))
		err = errors.Join(err,
			os.MkdirAll(filepath.Dir(target), 0o755), //nolint:gosec // skills are documents for other programs to read
			os.WriteFile(target, s.files[p], 0o644))  //nolint:gosec // skills are documents for other programs to read
	}
	return err
}
