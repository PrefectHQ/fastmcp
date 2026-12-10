package skills_test

import (
	"encoding/json"
	"fmt"
	"log"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func ExampleExtensionID() {
	fmt.Println(skills.ExtensionID)
	// Output: io.modelcontextprotocol/skills
}

func ExampleEntry() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	out, err := json.MarshalIndent(s.Entry(), "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output:
	// {
	//   "uri": "skill://review/SKILL.md",
	//   "frontmatter": {
	//     "description": "Review a pull request.",
	//     "name": "review"
	//   },
	//   "resources": [
	//     {
	//       "uri": "skill://review/SKILL.md",
	//       "digest": "sha256:771f7e636f81a248b6b577b9c10f0a9bda3842c68852a8a67d0fe984d23b10e1",
	//       "size": 78
	//     }
	//   ]
	// }
}

func ExampleResource() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	r := s.Entry().Resources[0]
	fmt.Println(r.URI)
	fmt.Println(r.Size, "bytes")
	fmt.Println(r.Digest)
	// Output:
	// skill://review/SKILL.md
	// 78 bytes
	// sha256:771f7e636f81a248b6b577b9c10f0a9bda3842c68852a8a67d0fe984d23b10e1
}

func ExampleListParams() {
	out, err := json.Marshal(skills.ListParams{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {}
}

func ExampleListResult() {
	var res skills.ListResult
	wire := `{"skills":[{"uri":"skill://review/SKILL.md","frontmatter":{"name":"review"},"resources":[]}],"ttlMs":60000,"cacheScope":"public"}`
	if err := json.Unmarshal([]byte(wire), &res); err != nil {
		log.Fatal(err)
	}
	for _, e := range res.Skills {
		fmt.Println(e.URI)
	}
	fmt.Println(res.TTLMs, res.CacheScope)
	// Output:
	// skill://review/SKILL.md
	// 60000 public
}

func ExampleGetParams() {
	out, err := json.Marshal(skills.GetParams{URI: "skill://review/SKILL.md"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {"uri":"skill://review/SKILL.md"}
}

func ExampleGetResult() {
	var res skills.GetResult
	wire := `{"skill":{"uri":"skill://review/SKILL.md","frontmatter":{"name":"review"},"resources":[]}}`
	if err := json.Unmarshal([]byte(wire), &res); err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Skill.URI, res.Skill.Frontmatter["name"])
	// Output: skill://review/SKILL.md review
}

func ExampleListResult_MarshalJSON() {
	out, err := json.Marshal(skills.ListResult{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {"ttlMs":0,"cacheScope":"private","skills":[],"resultType":"complete"}
}

func ExampleGetResult_MarshalJSON() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n", nil))
	out, err := json.Marshal(skills.GetResult{Skill: s.Entry()})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {"ttlMs":0,"cacheScope":"private","skill":{"uri":"skill://review/SKILL.md","frontmatter":{"description":"Review a pull request.","name":"review"},"resources":[{"uri":"skill://review/SKILL.md","digest":"sha256:771f7e636f81a248b6b577b9c10f0a9bda3842c68852a8a67d0fe984d23b10e1","size":78}]},"resultType":"complete"}
}
