package skills_test

import (
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/prefectlabs/fastmcp-go/skills"
)

func deploySkill() *skills.Skill {
	return skills.Must(skills.New("deploy", "Deploy a service.", "Run the script.\n",
		map[string][]byte{"scripts/run.md": []byte("go\n")}))
}

func ExampleScan() {
	root, err := os.MkdirTemp("", "skills")
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join(root, "ops", "deploy")
	if err = deploySkill().WriteDir(dir); err != nil {
		log.Fatal(err)
	}

	found, err := skills.Scan(root)
	if err != nil {
		log.Fatal(err)
	}
	for path, skill := range found {
		fmt.Println(path, skill.Name())
	}

	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output: ops/deploy deploy
}

func ExampleSkill_EntryAt() {
	fmt.Println(deploySkill().EntryAt("ops/deploy").URI)
	// Output: skill://ops/deploy/SKILL.md
}

func ExampleSkill_File() {
	content, ok := deploySkill().File("scripts/run.md")
	fmt.Printf("%q %t\n", content, ok)
	// Output: "go\n" true
}

func ExampleValidateCatalog() {
	err := skills.ValidateCatalog(map[string]*skills.Skill{"ops/review": deploySkill()})
	fmt.Println(err)
	// Output: skill path "ops/review" must end with the skill's name "deploy"
}

func ExampleLocate() {
	catalog := map[string]*skills.Skill{"ops/deploy": deploySkill()}

	path, _, file, ok := skills.Locate(catalog, "skill://ops/deploy/scripts/run.md")

	fmt.Println(path, file, ok)
	// Output: ops/deploy scripts/run.md true
}

func ExampleReadDirectory() {
	catalog := map[string]*skills.Skill{"ops/deploy": deploySkill()}

	children, err := skills.ReadDirectory(catalog, "skill://ops/deploy")
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range children {
		fmt.Println(r.Name, r.MIMEType)
	}
	// Output:
	// SKILL.md text/markdown
	// _manifest application/json
	// scripts inode/directory
}

func ExampleManifestFile() {
	fmt.Println(skills.FileURI("deploy", skills.ManifestFile))
	// Output: skill://deploy/_manifest
}

func ExampleFileMIMEType() {
	fmt.Println(skills.FileMIMEType("SKILL.md"), skills.FileMIMEType("data.bin"))
	// Output: text/markdown application/octet-stream
}

func ExampleDirectoryMIMEType() {
	fmt.Println(skills.DirectoryMIMEType)
	// Output: inode/directory
}

func ExampleReadDirectoryParams() {
	out, err := json.Marshal(skills.ReadDirectoryParams{URI: "skill://deploy/scripts"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {"uri":"skill://deploy/scripts"}
}

func ExampleReadDirectoryResult() {
	children, err := skills.ReadDirectory(map[string]*skills.Skill{"deploy": deploySkill()}, "skill://deploy/scripts")
	if err != nil {
		log.Fatal(err)
	}
	result := skills.ReadDirectoryResult{Resources: children}
	fmt.Println(result.Resources[0].URI)
	// Output: skill://deploy/scripts/run.md
}

func ExampleReadDirectoryResult_MarshalJSON() {
	out, err := json.Marshal(skills.ReadDirectoryResult{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {"ttlMs":0,"cacheScope":"private","resources":[],"resultType":"complete"}
}

func ExampleScanLogged() {
	found, err := skills.ScanLogged(slog.New(slog.DiscardHandler), "/etc/acme/skills")
	fmt.Println(len(found), err)
	// Output: 0 <nil>
}
