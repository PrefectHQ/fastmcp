package skills_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// served returns the interop skill's entry and the bytes a client reads
// for each of its resource URIs.
func served(t *testing.T) (skills.Entry, map[string][]byte) {
	t.Helper()
	s := interopSkill(t)
	files := map[string][]byte{}
	for p, data := range s.Files() {
		files[skills.FileURI("review", p)] = data
	}
	return s.Entry(), files
}

func TestFromEntryRoundTrip(t *testing.T) {
	t.Parallel()
	entry, files := served(t)
	// encoding/json decodes numbers as float64, so frontmatter compares as
	// JSON values.
	entry.Frontmatter["metadata"] = map[string]any{"n": 1.0}
	files["skill://review/SKILL.md"] = skillMD("metadata: {n: 1}")
	entry.Resources[0].Digest = digest(files["skill://review/SKILL.md"])
	entry.Resources[0].Size = int64(len(files["skill://review/SKILL.md"]))
	s, err := skills.FromEntry(entry, files)
	if err != nil {
		t.Fatal(err)
	}
	if got := maps.Collect(s.Files())["guide one.md"]; string(got) != "Use tests.\r\n" {
		t.Fatalf("got %q", got)
	}
}

func TestFromEntryWithAuthorityOnlySkillPath(t *testing.T) {
	t.Parallel()
	content := skillMD("")
	uri := "skill://review/SKILL.md"
	entry := skills.Entry{
		URI:         uri,
		Frontmatter: map[string]any{"name": "review", "description": "Review code."},
		Resources:   []skills.Resource{{URI: uri, Digest: digest(content), Size: int64(len(content))}},
	}
	if _, err := skills.FromEntry(entry, map[string][]byte{uri: content}); err != nil {
		t.Fatal(err)
	}
}

func TestFromEntryNestedSkillPath(t *testing.T) {
	t.Parallel()
	content := skillMD("")
	uri := "skill://team/tools/review/SKILL.md"
	entry := skills.Entry{
		URI:         uri,
		Frontmatter: map[string]any{"name": "review", "description": "Review code."},
		Resources:   []skills.Resource{{URI: uri, Digest: digest(content), Size: int64(len(content))}},
	}
	s, err := skills.FromEntry(entry, map[string][]byte{uri: content})
	if err != nil {
		t.Fatal(err)
	}
	if s.Name() != "review" {
		t.Fatalf("got %q", s.Name())
	}
}

func TestFromEntryErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change func(e *skills.Entry, files map[string][]byte)
		want   string
	}{
		"invalid frontmatter": {func(e *skills.Entry, _ map[string][]byte) { e.Frontmatter["name"] = "Bad" }, "name must be 1-64"},
		"no scheme":           {func(e *skills.Entry, _ map[string][]byte) { e.URI = "review/SKILL.md" }, "resource URI must include a scheme"},
		"dot-dot in uri":      {func(e *skills.Entry, _ map[string][]byte) { e.URI = "skill://review/%2E%2E/SKILL.md" }, "resource URI path contains an invalid segment"},
		"not SKILL.md":        {func(e *skills.Entry, _ map[string][]byte) { e.URI = "skill://review/README.md" }, "uri must identify a SKILL.md resource"},
		"no path":             {func(e *skills.Entry, _ map[string][]byte) { e.URI = "skill://review" }, "uri must identify a SKILL.md resource"},
		"wrong name":          {func(e *skills.Entry, _ map[string][]byte) { e.URI = "skill://other/SKILL.md" }, "the final skill-path segment in uri must equal frontmatter.name"},
		"bad digest":          {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].Digest = "sha256:XYZ" }, "needs a sha256 digest and a non-negative size"},
		"negative size":       {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].Size = -1 }, "needs a sha256 digest and a non-negative size"},
		"duplicate uri":       {func(e *skills.Entry, _ map[string][]byte) { e.Resources[2] = e.Resources[1] }, "resources must contain each URI exactly once"},
		"no SKILL.md":         {func(e *skills.Entry, _ map[string][]byte) { e.Resources = e.Resources[1:] }, "resources must include the skill's SKILL.md URI"},
		"bad resource uri":    {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "a+b.md" }, "resource URI must include a scheme"},
		"other scheme":        {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "file://review/a.md" }, "every resource URI must identify a file within the skill directory"},
		"other authority":     {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "skill://other/a.md" }, "every resource URI must identify a file within the skill directory"},
		"the skill directory": {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "skill://review/" }, "every resource URI must identify a file within the skill directory"},
		"encoded slash":       {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "skill://review/a%2Fb.md" }, "resource URI path contains an invalid segment"},
		"encoded backslash":   {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "skill://review/a%5Cb.md" }, "resource URI path contains an invalid segment"},
		"duplicate path":      {func(e *skills.Entry, _ map[string][]byte) { e.Resources[1].URI = "skill://review//data.bin" }, `duplicate skill file path: "data.bin"`},
		"missing file":        {func(_ *skills.Entry, files map[string][]byte) { delete(files, "skill://review/data.bin") }, `skill file "data.bin" was not provided`},
		"wrong size":          {func(_ *skills.Entry, files map[string][]byte) { files["skill://review/data.bin"] = []byte{0} }, `skill file "data.bin" is 1 bytes; the manifest promised 4`},
		"wrong digest":        {func(_ *skills.Entry, files map[string][]byte) { files["skill://review/data.bin"] = []byte{1, 2, 3, 4} }, `skill file "data.bin" does not match its manifest digest`},
		"invalid files": {func(e *skills.Entry, files map[string][]byte) {
			e.Resources[1].URI = "skill://review/data.bin/x"
			files[e.Resources[1].URI] = files["skill://review/a%2Bb.md"]
		}, "skill file is also used as a directory"},
		"frontmatter differs":     {func(e *skills.Entry, _ map[string][]byte) { e.Frontmatter["license"] = "MIT" }, `skill at "skill://review/SKILL.md" does not match its entry's frontmatter`},
		"frontmatter is not JSON": {func(e *skills.Entry, _ map[string][]byte) { e.Frontmatter["metadata"] = map[string]any{"f": func() {}} }, "does not match its entry's frontmatter"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry, files := served(t)
			tc.change(&entry, files)
			_, err := skills.FromEntry(entry, files)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// Python's urlsplit and unquote are lenient; these URIs name the same
// files as the canonical ones.
func TestFromEntryParsesURIsAsPython(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"uppercase scheme":      "SKILL://review/data.bin",
		"query and fragment":    "skill://review/data.bin?x=1#frag",
		"leading space and tab": " skill://review/data\t.bin",
		"lowercase escapes":     "skill://review/d%61ta.bin",
	}
	for name, uri := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry, files := served(t)
			files[uri] = files[entry.Resources[2].URI]
			entry.Resources[2].URI = uri
			if _, err := skills.FromEntry(entry, files); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A bad escape stays as written, as Python's unquote leaves it.
func TestFromEntryKeepsBadEscapes(t *testing.T) {
	t.Parallel()
	entry, files := served(t)
	uri := "skill://review/a%zz%4"
	files[uri] = files[entry.Resources[2].URI]
	entry.Resources[2].URI = uri
	s, err := skills.FromEntry(entry, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := maps.Collect(s.Files())["a%zz%4"]; !ok {
		t.Fatal("the file was not named a%zz%4")
	}
}
