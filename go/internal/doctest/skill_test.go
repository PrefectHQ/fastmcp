package doctest_test

import (
	"bytes"
	"maps"
	"path/filepath"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// TestFastMCPServerSkillServes checks that the skill this repository ships
// is valid and that a client reads back the same files a server serves.
func TestFastMCPServerSkillServes(t *testing.T) {
	t.Parallel()
	skill, err := skills.FromDir(filepath.Join(root, "skills", "fastmcp-server"))
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("docs")
	s.AddSkill(skill)
	c := fastmcptest.Connect(t, s)

	got, err := c.ReadSkill(t.Context(), "skill://fastmcp-server/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	want := maps.Collect(skill.Files())
	if !maps.EqualFunc(maps.Collect(got.Files()), want, bytes.Equal) {
		t.Errorf("read back %s, want %s", maps.Collect(got.Files()), want)
	}
	if len(want) != 4 {
		t.Errorf("the skill has %d files, want SKILL.md and three references", len(want))
	}
}
