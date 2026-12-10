package conformance

import (
	"github.com/prefectlabs/fastmcp-go/skills"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// addSkills serves one skill with a file in a subdirectory, so the
// sep-2640-skills-* scenarios have something to check. Without a skill the
// server does not declare the skills extension, and the suite skips every
// check of those scenarios.
func addSkills(s *fastmcp.Server) {
	s.AddSkill(skills.Must(skills.New(
		"conformance-demo",
		"A skill that the conformance suite reads",
		"# Conformance demo\n\nRead references/notes.md for the details.\n",
		map[string][]byte{"references/notes.md": []byte("# Notes\n\nThe details.\n")},
	)))
}
