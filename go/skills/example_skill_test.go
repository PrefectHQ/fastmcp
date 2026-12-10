package skills_test

import (
	"fmt"
	"maps"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func ExampleSkill() {
	s, err := skills.New("review", "Review a pull request.", "Read the diff first.\n", nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	for path, data := range s.Files() {
		fmt.Printf("%s:\n%s", path, data)
	}
	// Output:
	// SKILL.md:
	// ---
	// name: review
	// description: Review a pull request.
	// ---
	// Read the diff first.
}

func ExampleMust() {
	defer func() { fmt.Println("panic:", recover()) }()
	skills.Must(skills.New("Not A Name", "Review a pull request.", "", nil))
	// Output: panic: name must be 1-64 lowercase letters, digits, or hyphens; it cannot start or end with a hyphen or contain consecutive hyphens
}

func ExampleSkill_Name() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	fmt.Println(s.Name())
	// Output: review
}

func ExampleSkill_Files() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n",
		map[string][]byte{"checklists/go.md": []byte("- go vet passes\n")}))
	for path, data := range s.Files() {
		fmt.Println(path, len(data))
	}
	// Output:
	// SKILL.md 78
	// checklists/go.md 16
}

func ExampleSkill_Files_lookup() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n",
		map[string][]byte{"checklist.md": []byte("- Tests pass\n")}))
	// Files is an iterator, so collect it into a map to look up one path.
	files := maps.Collect(s.Files())
	fmt.Printf("%q\n", files["checklist.md"])
	// Output: "- Tests pass\n"
}

func ExampleSkill_Entry() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	e := s.Entry()
	fmt.Println(e.URI)
	fmt.Println(e.Frontmatter)
	for _, r := range e.Resources {
		fmt.Println(r.URI, r.Size, r.Digest)
	}
	// Output:
	// skill://review/SKILL.md
	// map[description:Review a pull request. name:review]
	// skill://review/SKILL.md 78 sha256:771f7e636f81a248b6b577b9c10f0a9bda3842c68852a8a67d0fe984d23b10e1
}
