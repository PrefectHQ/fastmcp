package skills_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func catalogSkill(t *testing.T, name string, files ...string) *skills.Skill {
	t.Helper()
	contents := map[string][]byte{}
	for _, f := range files {
		contents[f] = []byte("x")
	}
	return skills.Must(skills.New(name, "The "+name+" skill.", "Body", contents))
}

func TestValidateCatalog(t *testing.T) {
	t.Parallel()
	review := catalogSkill(t, "review")
	deploy := catalogSkill(t, "deploy")
	cases := map[string]struct {
		catalog map[string]*skills.Skill
		want    string
	}{
		"valid":            {map[string]*skills.Skill{"review": review, "ops/deploy": deploy}, ""},
		"empty":            {map[string]*skills.Skill{}, ""},
		"wrong last name":  {map[string]*skills.Skill{"ops/review": deploy}, `skill path "ops/review" must end with the skill's name "deploy"`},
		"absolute":         {map[string]*skills.Skill{"/review": review}, "skill file path must be relative POSIX"},
		"relative segment": {map[string]*skills.Skill{"../review": review}, "invalid segment"},
		"nested":           {map[string]*skills.Skill{"review": review, "review/deploy": deploy}, "is nested inside another skill"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := skills.ValidateCatalog(tc.catalog)
			if got := fmt.Sprint(err); (tc.want == "" && err != nil) || (tc.want != "" && !strings.Contains(got, tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLocate(t *testing.T) {
	t.Parallel()
	review, deploy := catalogSkill(t, "review"), catalogSkill(t, "deploy")
	catalog := map[string]*skills.Skill{"review": review, "ops/deploy": deploy}
	cases := map[string][3]string{
		"skill://review/SKILL.md":          {"review", "SKILL.md"},
		"skill://review/_manifest":         {"review", "_manifest"},
		"skill://ops/deploy/refs/a%20b.md": {"ops/deploy", "refs/a b.md"},
		"skill://review/missing":           {"review", "missing"},
	}
	for uri, want := range cases {
		t.Run(uri, func(t *testing.T) {
			t.Parallel()
			path, skill, file, ok := skills.Locate(catalog, uri)
			if !ok || path != want[0] || file != want[1] || skill != catalog[want[0]] {
				t.Fatalf("got %q %q %v", path, file, ok)
			}
		})
	}
}

func TestLocateRefusesWhatNoSkillServes(t *testing.T) {
	t.Parallel()
	catalog := map[string]*skills.Skill{"review": catalogSkill(t, "review")}

	for _, uri := range []string{"file://review/SKILL.md", "skill://other/SKILL.md", "skill://review", "skill://reviewer/x"} {
		if _, _, _, ok := skills.Locate(catalog, uri); ok {
			t.Errorf("%q was located", uri)
		}
	}
}

func directoryOf(t *testing.T, catalog map[string]*skills.Skill, uri string) []string {
	t.Helper()
	children, err := skills.ReadDirectory(catalog, uri)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range children {
		got = append(got, c.Name+" "+c.MIMEType+" "+c.URI)
	}
	return got
}

func TestReadDirectoryListsDirectChildren(t *testing.T) {
	t.Parallel()
	catalog := map[string]*skills.Skill{
		"review":     catalogSkill(t, "review", "refs/a.md", "refs/deep/b.txt", "data.bin"),
		"ops/deploy": catalogSkill(t, "deploy", "run.json"),
	}
	cases := map[string][]string{
		"skill://review": {
			"SKILL.md text/markdown skill://review/SKILL.md",
			"_manifest application/json skill://review/_manifest",
			"data.bin application/octet-stream skill://review/data.bin",
			"refs inode/directory skill://review/refs",
		},
		"skill://review/refs": {
			"a.md text/markdown skill://review/refs/a.md",
			"deep inode/directory skill://review/refs/deep",
		},
		"skill://review/refs/deep": {"b.txt text/plain skill://review/refs/deep/b.txt"},
		"skill://ops":              {"deploy inode/directory skill://ops/deploy"},
		"skill://ops/deploy": {
			"SKILL.md text/markdown skill://ops/deploy/SKILL.md",
			"_manifest application/json skill://ops/deploy/_manifest",
			"run.json application/json skill://ops/deploy/run.json",
		},
	}
	for uri, want := range cases {
		t.Run(uri, func(t *testing.T) {
			t.Parallel()
			got := directoryOf(t, catalog, uri)
			if !slices.Equal(got, want) {
				t.Fatalf("got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestReadDirectoryDescribesSkillMD(t *testing.T) {
	t.Parallel()
	catalog := map[string]*skills.Skill{"review": catalogSkill(t, "review")}

	children, err := skills.ReadDirectory(catalog, "skill://review")
	if err != nil {
		t.Fatal(err)
	}

	if children[0].Name != "SKILL.md" || children[0].Description != "The review skill." || children[1].Description != "" {
		t.Fatalf("got %+v %+v", children[0], children[1])
	}
}

func TestReadDirectoryRefusesWhatIsNotADirectory(t *testing.T) {
	t.Parallel()
	catalog := map[string]*skills.Skill{"review": catalogSkill(t, "review", "refs/a.md")}
	cases := map[string]string{
		"a file":           "skill://review/refs/a.md",
		"skill file":       "skill://review/SKILL.md",
		"unknown":          "skill://other",
		"unknown below":    "skill://review/nope",
		"a prefix of name": "skill://rev",
	}
	for name, uri := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := skills.ReadDirectory(catalog, uri); err == nil || !strings.HasPrefix(err.Error(), "unknown directory: ") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestReadDirectoryRefusesAnInvalidURI(t *testing.T) {
	t.Parallel()
	catalog := map[string]*skills.Skill{"review": catalogSkill(t, "review")}
	cases := map[string]string{
		"another scheme": "file://review",
		"no authority":   "skill://",
		"trailing slash": "skill://review/",
		"query":          "skill://review?x=1",
		"fragment":       "skill://review#x",
		"empty segment":  "skill://review//refs",
		"dot":            "skill://review/./refs",
		"dot dot":        "skill://review/%2e%2e",
	}
	for name, uri := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := skills.ReadDirectory(catalog, uri)
			if err == nil || !strings.Contains(err.Error(), "invalid directory URI") {
				t.Fatalf("got %v", err)
			}
		})
	}
}
