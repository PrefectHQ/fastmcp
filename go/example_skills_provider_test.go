package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// exampleSkillsRoot writes the skills ops/deploy and review below a new
// directory and returns it.
func exampleSkillsRoot() string {
	root, err := os.MkdirTemp("", "skills")
	if err != nil {
		log.Fatal(err)
	}
	deploy := skills.Must(skills.New("deploy", "Deploy a service.", "Run the script.\n",
		map[string][]byte{"scripts/run.md": []byte("go\n")}))
	review := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	if err := deploy.WriteDir(filepath.Join(root, "ops", "deploy")); err != nil {
		log.Fatal(err)
	}
	if err := review.WriteDir(filepath.Join(root, "review")); err != nil {
		log.Fatal(err)
	}
	return root
}

func ExampleNewSkillsDirectoryProvider() {
	root := exampleSkillsRoot()
	provider, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		log.Fatal(err)
	}

	s := fastmcp.New("skills")
	s.AddSkillsProvider(provider)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range entries {
		fmt.Println(e.URI)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output:
	// skill://ops/deploy/SKILL.md
	// skill://review/SKILL.md
}

func ExampleServer_AddSkillsProvider() {
	root := exampleSkillsRoot()
	provider, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		log.Fatal(err)
	}
	s := fastmcp.New("skills")
	s.AddSkill(skills.Must(skills.New("triage", "Label new issues.", "Pick labels.\n", nil)))
	s.AddSkillsProvider(provider)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(entries), "skills")
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output: 3 skills
}

func ExampleSkillsReloadOnRequest() {
	root := exampleSkillsRoot()
	provider, err := fastmcp.NewSkillsDirectoryProvider([]string{root}, fastmcp.SkillsReloadOnRequest())
	if err != nil {
		log.Fatal(err)
	}
	s := fastmcp.New("skills")
	s.AddSkillsProvider(provider)
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}

	later := skills.Must(skills.New("later", "Added while serving.", "Hello.\n", nil))
	if err = later.WriteDir(filepath.Join(root, "later")); err != nil {
		log.Fatal(err)
	}
	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(entries), "skills")
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output: 3 skills
}

func ExampleSkillsDirectoryProvider() {
	root := exampleSkillsRoot()
	provider, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		log.Fatal(err)
	}

	found, err := provider.Skills(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	for _, path := range slices.Sorted(maps.Keys(found)) {
		fmt.Println(path)
	}
	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output:
	// ops/deploy
	// review
}

func ExampleSkillsDirectoryProvider_Reload() {
	root := exampleSkillsRoot()
	provider, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		log.Fatal(err)
	}

	later := skills.Must(skills.New("later", "Added while serving.", "Hello.\n", nil))
	if err = later.WriteDir(filepath.Join(root, "later")); err != nil {
		log.Fatal(err)
	}
	if err = provider.Reload(); err != nil {
		log.Fatal(err)
	}

	found, err := provider.Skills(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(found), "skills")
	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output: 3 skills
}

// SkillsDirectoryOption is the type of SkillsReloadOnRequest's result.
func ExampleSkillsDirectoryOption() {
	options := []fastmcp.SkillsDirectoryOption{fastmcp.SkillsReloadOnRequest()}
	_, err := fastmcp.NewSkillsDirectoryProvider(nil, options...)
	fmt.Println(err)
	// Output: <nil>
}

// exampleHome writes the skill review to dir in a new home directory,
// makes it the user's home directory, and returns it with a function that
// restores the old one.
func exampleHome(dir string) (home string, restore func()) {
	home, err := os.MkdirTemp("", "home")
	if err != nil {
		log.Fatal(err)
	}
	review := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	if err = review.WriteDir(filepath.Join(home, filepath.FromSlash(dir), "review")); err != nil {
		log.Fatal(err)
	}
	old := map[string]string{"HOME": os.Getenv("HOME"), "USERPROFILE": os.Getenv("USERPROFILE")}
	for name := range old {
		if err = os.Setenv(name, home); err != nil {
			log.Fatal(err)
		}
	}
	return home, func() {
		for name, value := range old {
			if err := os.Setenv(name, value); err != nil {
				log.Fatal(err)
			}
		}
	}
}

// exampleVendor prints the skills a vendor provider reads from dir in the
// user's home directory.
func exampleVendor(dir string, newProvider func(...fastmcp.SkillsDirectoryOption) (*fastmcp.SkillsDirectoryProvider, error)) {
	home, restore := exampleHome(dir)
	provider, err := newProvider()
	restore()
	if err != nil {
		log.Fatal(err)
	}
	found, err := provider.Skills(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	for path := range found {
		fmt.Println(path)
	}
	if err := os.RemoveAll(home); err != nil {
		log.Fatal(err)
	}
}

func ExampleClaudeSkillsProvider() {
	exampleVendor(".claude/skills", fastmcp.ClaudeSkillsProvider)
	// Output: review
}

func ExampleCursorSkillsProvider() {
	exampleVendor(".cursor/skills", fastmcp.CursorSkillsProvider)
	// Output: review
}

func ExampleVSCodeSkillsProvider() {
	exampleVendor(".copilot/skills", fastmcp.VSCodeSkillsProvider)
	// Output: review
}

func ExampleCopilotSkillsProvider() {
	exampleVendor(".copilot/skills", fastmcp.CopilotSkillsProvider)
	// Output: review
}

func ExampleCodexSkillsProvider() {
	exampleVendor(".codex/skills", fastmcp.CodexSkillsProvider)
	// Output: review
}

func ExampleGeminiSkillsProvider() {
	exampleVendor(".gemini/skills", fastmcp.GeminiSkillsProvider)
	// Output: review
}

func ExampleGooseSkillsProvider() {
	exampleVendor(".config/agents/skills", fastmcp.GooseSkillsProvider)
	// Output: review
}

func ExampleOpenCodeSkillsProvider() {
	exampleVendor(".config/opencode/skills", fastmcp.OpenCodeSkillsProvider)
	// Output: review
}

func ExampleNewSkillCatalogProvider() {
	deploy := skills.Must(skills.New("deploy", "Deploy a service.", "Run the script.\n", nil))
	provider := fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return map[string]*skills.Skill{"ops/deploy": deploy}, nil
	})

	s := fastmcp.New("skills")
	s.AddSkillsProvider(provider)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "skill://ops/deploy/SKILL.md")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].URI)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: skill://ops/deploy/SKILL.md
}

// exampleCatalog serves the skill deploy at ops/deploy.
func exampleCatalog() *fastmcp.SkillCatalogProvider {
	deploy := skills.Must(skills.New("deploy", "Deploy a service.", "Run the script.\n", nil))
	return fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		return map[string]*skills.Skill{"ops/deploy": deploy}, nil
	})
}

func ExampleSkillCatalogProvider() {
	var provider fastmcp.SkillsProvider = exampleCatalog()
	var source fastmcp.SkillSource = provider

	found, err := source.Skills(context.Background())
	fmt.Println(len(found), err)
	// Output: 1 <nil>
}

func ExampleSkillCatalogProvider_Skills() {
	found, err := exampleCatalog().Skills(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(found["ops/deploy"].Name())
	// Output: deploy
}

func ExampleSkillCatalogProvider_ListResources() {
	resources, err := exampleCatalog().ListResources(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range resources {
		fmt.Println(r.Name)
	}
	// Output:
	// ops/deploy/SKILL.md
	// ops/deploy/_manifest
}

func ExampleSkillCatalogProvider_ReadResource() {
	req := &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "skill://ops/deploy/SKILL.md"}}

	res, served, err := exampleCatalog().ReadResource(context.Background(), req)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(served, res.Contents[0].MIMEType)
	// Output: true text/markdown
}

// SkillLoader is the type of the function NewSkillCatalogProvider takes.
func ExampleSkillLoader() {
	var load fastmcp.SkillLoader = func(context.Context) (map[string]*skills.Skill, error) { return nil, nil }

	found, err := fastmcp.NewSkillCatalogProvider(load).Skills(context.Background())
	fmt.Println(len(found), err)
	// Output: 0 <nil>
}

// A SkillSource is the skills side of a SkillsProvider.
func ExampleSkillSource() {
	var source fastmcp.SkillSource = exampleCatalog()

	found, err := source.Skills(context.Background())
	fmt.Println(len(found), err)
	// Output: 1 <nil>
}

// A SkillsProvider is a Provider that is also a SkillSource.
func ExampleSkillsProvider() {
	var provider fastmcp.SkillsProvider = exampleCatalog()

	fastmcp.New("skills").AddSkillsProvider(provider)
	// Output:
}

func ExampleNewSkillsDirectoryProvider_roots() {
	provider, err := fastmcp.NewSkillsDirectoryProvider(
		[]string{"/etc/acme/skills", "/usr/share/acme/skills"},
		fastmcp.SkillsReloadOnRequest(),
	)
	if err != nil {
		log.Fatal(err)
	}

	s := fastmcp.New("acme")
	s.AddSkillsProvider(provider)

	found, err := provider.Skills(context.Background())
	fmt.Println(len(found), err)
	// Output: 0 <nil>
}

// The Claude provider reads the skills in the home directory of whoever
// runs the example, so it is compiled and not run.
func ExampleClaudeSkillsProvider_server() {
	provider, err := fastmcp.ClaudeSkillsProvider()
	if err != nil {
		log.Fatal(err)
	}

	s := fastmcp.New("my skills")
	s.AddSkillsProvider(provider)
}

func ExampleNewSkillCatalogProvider_loader() {
	provider := fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
		runbook := skills.Must(skills.New("runbook", "Handle an incident.", "Page the on-call.\n", nil))
		return map[string]*skills.Skill{"ops/runbook": runbook}, nil
	})

	s := fastmcp.New("acme")
	s.AddSkillsProvider(provider)
}
