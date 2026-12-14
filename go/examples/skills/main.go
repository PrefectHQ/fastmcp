// Command skills combines bundled skills with a per-user project catalog.
package main

import (
	"context"
	"embed"
	"log"
	"os"
	"os/signal"
	"slices"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

//go:embed sample_skills
var files embed.FS

// The HTTP test supplies identities through a local static verifier.
func projectSkills(ctx context.Context) (map[string]*skills.Skill, error) {
	token, ok := fastmcp.AccessToken(ctx)
	if !ok {
		return nil, nil
	}
	var project, guide string
	switch token.Subject {
	case "alice":
		project = "Platform"
		guide = "For a production outage, page the on-call engineer."
	case "bob":
		project = "Developer Experience"
		guide = "For a broken quickstart, assign the docs maintainer."
	default:
		return nil, nil
	}
	catalog := map[string]*skills.Skill{
		"issue-triage": skills.Must(skills.New("issue-triage", "Triage new issues for your project.", "Triage open issues in "+project+". Assign owners using routing.md.", map[string][]byte{"routing.md": []byte(guide)})),
	}
	if slices.Contains(token.Scopes, "releases:write") {
		catalog["release-notes"] = skills.Must(skills.New("release-notes", "Draft release notes for your project.", "Summarize recent changes in "+project+".", nil))
	}
	return catalog, nil
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Skills Server")
	for _, dir := range []string{"sample_skills/code-review", "sample_skills/pdf-processing"} {
		s.AddSkill(skills.Must(skills.FromFS(files, dir)))
	}
	s.AddSkillsProvider(fastmcp.NewSkillCatalogProvider(projectSkills))
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
