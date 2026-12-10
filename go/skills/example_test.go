package skills_test

import (
	"fmt"
	"testing/fstest"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func ExampleNew() {
	s := skills.Must(skills.New("release-notes", "Write release notes from merged pull requests.",
		"# Release notes\n\nGroup changes by theme.\n",
		map[string][]byte{"template.md": []byte("## Highlights\n")}))
	for path, data := range s.Files() {
		fmt.Printf("%s: %d bytes\n", path, len(data))
	}
	// Output:
	// SKILL.md: 129 bytes
	// template.md: 14 bytes
}

func ExampleFromFS() {
	fsys := fstest.MapFS{
		"skills/review/SKILL.md": {Data: []byte("---\nname: review\ndescription: Review code.\n---\nRead the diff.\n")},
	}
	s, err := skills.FromFS(fsys, "skills/review")
	if err != nil {
		panic(err)
	}
	fmt.Println(s.Name(), s.Entry().URI)
	// Output: review skill://review/SKILL.md
}

func ExampleFileURI() {
	fmt.Println(skills.FileURI("my skill", "a+b.md"))
	// Output: skill://my%20skill/a%2Bb.md
}

func ExampleSkill_Manifest() {
	s := skills.Must(skills.New("review", "Review code.", "Read the diff.\n", nil))
	fmt.Println(string(s.Manifest()))
	// Output:
	// {
	//   "skill": "review",
	//   "files": [
	//     {
	//       "path": "SKILL.md",
	//       "size": 62,
	//       "hash": "sha256:d8eb13a1e641d51d83b23cce35cd54aa7bf1482864ecaddf4b525814e1244c72"
	//     }
	//   ]
	// }
}

func ExampleFromEntry() {
	s := skills.Must(skills.New("review", "Review code.", "Read the diff.\n", nil))
	files := map[string][]byte{}
	for path, data := range s.Files() {
		files[skills.FileURI(s.Name(), path)] = data
	}
	copied, err := skills.FromEntry(s.Entry(), files)
	fmt.Println(copied.Name(), err)
	// Output: review <nil>
}
