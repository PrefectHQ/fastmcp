package skills_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// skillMD builds a SKILL.md with a valid name and description followed by
// extra frontmatter lines.
func skillMD(extra string) []byte {
	return []byte("---\nname: review\ndescription: Review code.\n" + extra + "\n---\nBody\n")
}

func fromSkillMD(content []byte) (*skills.Skill, error) {
	return skills.FromFS(fstest.MapFS{"review/SKILL.md": {Data: content}}, "review")
}

// extraFrontmatter returns the frontmatter fields other than name and
// description as JSON.
func extraFrontmatter(t *testing.T, s *skills.Skill) string {
	t.Helper()
	fm := s.Entry().Frontmatter
	delete(fm, "name")
	delete(fm, "description")
	data, err := json.Marshal(fm)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The expected values are what Python FastMCP's parse_frontmatter returns
// for the same YAML, encoded by Python's json.dumps.
func TestFrontmatterValuesMatchPyYAML(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"a: yes":                             `{"a":true}`,
		"a: 1:30":                            `{"a":90}`,
		"a: -1:30":                           `{"a":-90}`,
		"a: 1e3":                             `{"a":"1e3"}`,
		"a: 0o17":                            `{"a":"0o17"}`,
		"a: 017":                             `{"a":15}`,
		"a: 0x1F":                            `{"a":31}`,
		"a: 0b101":                           `{"a":5}`,
		"a: 1_000":                           `{"a":1000}`,
		"a: 0":                               `{"a":0}`,
		"a: 1.0":                             `{"a":1.0}`,
		"a: 1e16":                            `{"a":"1e16"}`,
		"a: 1.0e+16":                         `{"a":1e+16}`,
		"a: 1.5e+100":                        `{"a":1.5e+100}`,
		"a: 0.00001":                         `{"a":1e-05}`,
		"a: 0.001":                           `{"a":0.001}`,
		"a: 123.25":                          `{"a":123.25}`,
		"a: -2.5":                            `{"a":-2.5}`,
		"a: 190:20:30.15":                    `{"a":685230.15}`,
		"a: ~":                               `{"a":null}`,
		"a:":                                 `{"a":null}`,
		"a: !!str yes":                       `{"a":"yes"}`,
		"a: !!int 12":                        `{"a":12}`,
		"a: !!float 3":                       `{"a":3.0}`,
		"a: !!bool On":                       `{"a":true}`,
		"a: !!null x":                        `{"a":null}`,
		"a: 123456789012345678901234567890":  `{"a":123456789012345678901234567890}`,
		"a: 'q'":                             `{"a":"q"}`,
		"a: [1, x]":                          `{"a":[1,"x"]}`,
		"a: &x 1":                            `{"a":1}`,
		"metadata: {k: v}\nlicense: MIT":     `{"license":"MIT","metadata":{"k":"v"}}`,
		"allowed-tools: [read, write]":       `{"allowed-tools":["read","write"]}`,
		"allowed-tools: read write":          `{"allowed-tools":"read write"}`,
		"compatibility: Needs git and a TTY": `{"compatibility":"Needs git and a TTY"}`,
	}
	for yaml, want := range cases {
		t.Run(yaml, func(t *testing.T) {
			t.Parallel()
			s, err := fromSkillMD(skillMD(yaml))
			if err != nil {
				t.Fatal(err)
			}
			if got := extraFrontmatter(t, s); got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}

func TestFrontmatterErrors(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 1025)
	cases := map[string]struct{ content, want string }{
		"no frontmatter":          {"# Review\n", "SKILL.md must begin with YAML frontmatter"},
		"not UTF-8":               {"---\nname: review\n---\n\xff", "SKILL.md is not valid UTF-8"},
		"bad YAML":                {"---\nname: [\n---\n", "frontmatter is not valid YAML"},
		"empty":                   {"---\n\n---\n", "frontmatter must be a mapping"},
		"list":                    {"---\n- a\n---\n", "frontmatter must be a mapping"},
		"alias":                   {string(skillMD("a: &x 1\nb: *x")), "frontmatter must not use YAML aliases"},
		"alias key":               {string(skillMD("a: &x k\n*x : 1")), "frontmatter must not use YAML aliases"},
		"alias in list":           {string(skillMD("a: &x 1\nb: [*x]")), "frontmatter must not use YAML aliases"},
		"int key":                 {string(skillMD("1: x")), "frontmatter mapping keys must be strings"},
		"duplicate key":           {string(skillMD("a: 1\na: 2")), "duplicate frontmatter key: a"},
		"timestamp":               {string(skillMD("a: 2024-01-01")), "frontmatter must contain only finite JSON values"},
		"value tag":               {string(skillMD("a: =")), "frontmatter must contain only finite JSON values"},
		"merge key":               {string(skillMD("<<: x")), "frontmatter must contain only finite JSON values"},
		"infinity":                {string(skillMD("a: .inf")), "frontmatter must contain only finite JSON values"},
		"nan":                     {string(skillMD("a: .nan")), "frontmatter must contain only finite JSON values"},
		"overflow":                {string(skillMD("a: !!float 1e400")), "frontmatter must contain only finite JSON values"},
		"bad float":               {string(skillMD("a: !!float x")), "frontmatter must contain only finite JSON values"},
		"bad sexagesimal float":   {string(skillMD("a: !!float 1:x")), "frontmatter must contain only finite JSON values"},
		"binary":                  {string(skillMD("a: !!binary aGk=")), "frontmatter must contain only finite JSON values"},
		"set":                     {string(skillMD("a: !!set {x: null}")), "frontmatter must contain only finite JSON values"},
		"omap":                    {string(skillMD("a: !!omap [x: 1]")), "frontmatter must contain only finite JSON values"},
		"bad int":                 {string(skillMD("a: !!int abc")), "frontmatter has an invalid integer: abc"},
		"bad sexagesimal int":     {string(skillMD("a: !!int 1:x")), "frontmatter has an invalid integer: 1:x"},
		"bad bool":                {string(skillMD("a: !!bool maybe")), "frontmatter has an invalid boolean: maybe"},
		"missing name":            {"---\ndescription: d\n---\n", "name must be 1-64"},
		"name is a bool":          {"---\nname: yes\ndescription: d\n---\n", "name must be 1-64"},
		"name uppercase":          {"---\nname: Review\ndescription: d\n---\n", "name must be 1-64"},
		"name leading hyphen":     {"---\nname: -review\ndescription: d\n---\n", "name must be 1-64"},
		"name trailing hyphen":    {"---\nname: review-\ndescription: d\n---\n", "name must be 1-64"},
		"name double hyphen":      {"---\nname: re--view\ndescription: d\n---\n", "name must be 1-64"},
		"name too long":           {"---\nname: " + strings.Repeat("a", 65) + "\ndescription: d\n---\n", "name must be 1-64"},
		"missing description":     {"---\nname: review\n---\n", "description must contain 1-1024 characters"},
		"blank description":       {"---\nname: review\ndescription: \"\\x1c \\t\"\n---\n", "description must contain 1-1024 characters"},
		"long description":        {"---\nname: review\ndescription: " + long + "\n---\n", "description must contain 1-1024 characters"},
		"license not a string":    {string(skillMD("license: 1")), "license must be a string"},
		"allowed-tools mixed":     {string(skillMD("allowed-tools: [read, 1]")), "allowed-tools must be a string or a list of strings"},
		"allowed-tools mapping":   {string(skillMD("allowed-tools: {a: b}")), "allowed-tools must be a string or a list of strings"},
		"compatibility a number":  {string(skillMD("compatibility: 1")), "compatibility must be a string"},
		"compatibility empty":     {string(skillMD("compatibility: ''")), "compatibility must contain 1-500 characters"},
		"compatibility too long":  {string(skillMD("compatibility: " + strings.Repeat("x", 501))), "compatibility must contain 1-500 characters"},
		"metadata not a mapping":  {string(skillMD("metadata: [a]")), "metadata must be a mapping"},
		"unterminated":            {"---\nname: review\ndescription: d\n", "SKILL.md must begin with YAML frontmatter"},
		"text before frontmatter": {"\n---\nname: review\ndescription: d\n---\n", "SKILL.md must begin with YAML frontmatter"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := fromSkillMD([]byte(tc.content))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestFrontmatterLineEndings(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"byte-order mark and CRLF": "\ufeff---\r\nname: review\r\ndescription: Review code.\r\n---\r\n\r\nBody\r\n",
		"LF":                       "---\nname: review\ndescription: Review code.\n---\nBody\n",
		"nothing after the fence":  "---\nname: review\ndescription: Review code.\n---",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := fromSkillMD([]byte(content))
			if err != nil {
				t.Fatal(err)
			}
			if s.Name() != "review" {
				t.Fatalf("got name %q", s.Name())
			}
		})
	}
}
