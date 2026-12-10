package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/skills"
)

func ExampleServer_AddSkill() {
	triage := skills.Must(skills.New("issue-triage", "Label and route new issues.",
		"# Issue triage\n\nRead the issue, then pick labels from labels.md.\n",
		map[string][]byte{"labels.md": []byte("- bug\n- feature\n")}))

	s := fastmcp.New("tracker")
	s.AddSkill(triage)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range entries[0].Resources {
		fmt.Println(r.URI)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// skill://issue-triage/SKILL.md
	// skill://issue-triage/labels.md
}
