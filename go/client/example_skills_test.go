package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// newSkillServer returns a server that serves one skill with one
// supporting file.
func newSkillServer() *fastmcp.Server {
	s := fastmcp.New("notes")
	s.AddSkill(skills.Must(skills.New("release-notes", "Write release notes from merged pull requests.",
		"# Release notes\n\nFill in template.md.\n",
		map[string][]byte{"template.md": []byte("## Highlights\n")})))
	return s
}

func ExampleClient_ListSkills() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newSkillServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range entries {
		fmt.Println(e.URI, e.Frontmatter["description"])
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: skill://release-notes/SKILL.md Write release notes from merged pull requests.
}

func ExampleClient_GetSkill() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newSkillServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	entry, err := c.GetSkill(ctx, "skill://release-notes/SKILL.md")
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range entry.Resources {
		fmt.Println(r.URI, r.Size)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// skill://release-notes/SKILL.md 126
	// skill://release-notes/template.md 14
}

func ExampleClient_ReadSkill() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newSkillServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	skill, err := c.ReadSkill(ctx, "skill://release-notes/SKILL.md")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(skill.Name())
	for path, data := range skill.Files() {
		fmt.Println(path, len(data))
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// release-notes
	// SKILL.md 126
	// template.md 14
}

func ExampleErrNoSkillsExtension() {
	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("no-skills").InMemory())
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.ListSkills(ctx)
	fmt.Println(errors.Is(err, client.ErrNoSkillsExtension))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}
