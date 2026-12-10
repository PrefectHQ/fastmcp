package skills_test

import (
	"embed"
	"fmt"
	"log"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// skillFiles holds the fastmcp-server skill that ships in this module, in
// the directory next to this file.
//
//go:embed fastmcp-server
var skillFiles embed.FS

func ExampleFromFS_embed() {
	s, err := skills.FromFS(skillFiles, "fastmcp-server")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(s.Name())
	// Output: fastmcp-server
}
