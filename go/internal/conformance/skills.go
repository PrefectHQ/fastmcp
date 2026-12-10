package conformance

import (
	"context"

	"github.com/prefectlabs/fastmcp-go/skills"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// addSkills serves one skill with a file in a subdirectory, and a second
// one from a provider at a path of two segments, so the sep-2640-skills-*
// scenarios have both kinds to check, and the directory scenario has a
// directory below a directory. Without a skill the server does not declare
// the skills extension, and the suite skips every check of those scenarios.
func addSkills(s *fastmcp.Server) {
	s.AddSkill(skills.Must(skills.New(
		"conformance-demo",
		"A skill that the conformance suite reads",
		"# Conformance demo\n\nRead references/notes.md for the details.\n",
		map[string][]byte{"references/notes.md": []byte("# Notes\n\nThe details.\n")},
	)))
	nested := skills.Must(skills.New(
		"conformance-nested",
		"A skill that a provider serves below another path",
		"# Conformance nested\n",
		map[string][]byte{"scripts/run.md": []byte("# Run\n")},
	))
	s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return map[string]*skills.Skill{"team/conformance-nested": nested}, nil
	}))
}
