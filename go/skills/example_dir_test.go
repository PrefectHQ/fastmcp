package skills_test

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func ExampleFromDir() {
	root, err := os.MkdirTemp("", "skills")
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join(root, "review")
	if err = os.Mkdir(dir, 0o750); err != nil {
		log.Fatal(err)
	}
	skillMD := "---\nname: review\ndescription: Review a pull request.\n---\nRead the diff first.\n"
	if err = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o600); err != nil {
		log.Fatal(err)
	}

	s, err := skills.FromDir(dir)
	fmt.Println(s.Name(), err)

	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output: review <nil>
}

func ExampleSkill_WriteDir() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n",
		map[string][]byte{"checklist.md": []byte("- Tests pass\n")}))

	root, err := os.MkdirTemp("", "skills")
	if err != nil {
		log.Fatal(err)
	}
	// The directory's name must be the skill's name, so FromDir can read
	// it back.
	dir := filepath.Join(root, s.Name())
	if err = s.WriteDir(dir); err != nil {
		log.Fatal(err)
	}

	back, err := skills.FromDir(dir)
	if err != nil {
		log.Fatal(err)
	}
	for path := range back.Files() {
		fmt.Println(path)
	}

	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output:
	// SKILL.md
	// checklist.md
}
