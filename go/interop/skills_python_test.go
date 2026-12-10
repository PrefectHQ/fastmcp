//go:build interop

// Package interop_test checks that fastmcp-go and Python FastMCP read each
// other's skills byte for byte, over stdio, in both directions. It needs uv
// and network access, so it runs only with the interop build tag, through
// `make interop`.
package interop_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// serveEnv makes the test binary serve goServer on stdio instead of running
// tests, so the Python peer can start it as a stdio server.
const serveEnv = "FASTMCP_INTEROP_SERVE"

const script = "testdata/skills_python.py"

// files must stay equal to FILES in testdata/skills_python.py. They cover a
// byte-order mark and CRLF line ends in SKILL.md, a space and a plus sign
// in file names, and bytes that are not UTF-8.
var files = map[string][]byte{
	"SKILL.md":     []byte("\xef\xbb\xbf---\r\nname: review\r\ndescription: Review code.\r\n---\r\n\r\nRead guide one.md.\r\n"),
	"guide one.md": []byte("Use tests.\r\n"),
	"a+b.md":       []byte("A plus sign in the file name.\n"),
	"data.bin":     {0, 255, 13, 10},
}

func TestMain(m *testing.M) {
	if os.Getenv(serveEnv) == "1" {
		os.Exit(serveGo())
	}
	os.Exit(m.Run())
}

// serveGo runs the Go server on stdio and returns the process's exit code.
func serveGo() int {
	root, err := os.MkdirTemp("", "skills")
	if err != nil {
		log.Print(err)
		return 1
	}
	defer os.RemoveAll(root) //nolint:errcheck // the directory is in the temporary directory
	s, err := goServer(root)
	if err == nil {
		err = s.Run(context.Background())
	}
	if err != nil {
		log.Print(err)
		return 1
	}
	return 0
}

// deployFiles is the skill that Go serves from a directory at ops/deploy,
// below a folder that is not a skill, so its path has two segments.
var deployFiles = map[string][]byte{
	"SKILL.md":       []byte("---\nname: deploy\ndescription: Deploy a service.\n---\nRun scripts/run.md.\n"),
	"scripts/run.md": []byte("Run it.\n"),
}

// writeTree writes a skill folder for each of files below root/dir.
func writeTree(root, dir string, files map[string][]byte) error {
	for name, data := range files {
		path := filepath.Join(root, filepath.FromSlash(dir), filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// goServer serves the review and checkout skills as AddSkill does, and the
// skills below root with a SkillsDirectoryProvider, after it writes deploy
// there.
func goServer(root string) (*fastmcp.Server, error) {
	if err := writeTree(root, "ops/deploy", deployFiles); err != nil {
		return nil, err
	}
	provider, err := fastmcp.NewSkillsDirectoryProvider([]string{root})
	if err != nil {
		return nil, err
	}
	fsys := fstest.MapFS{}
	for name, data := range files {
		fsys["review/"+name] = &fstest.MapFile{Data: data}
	}
	s := fastmcp.New("Go Skills", fastmcp.WithPageSize(1))
	s.AddSkill(skills.Must(skills.FromFS(fsys, "review")))
	s.AddSkill(skills.Must(skills.New("checkout", "Check out a cart.", "Confirm the cart.", nil)))
	s.AddSkillsProvider(provider)
	return s, nil
}

// allSkills is every skill the Go server lists, in URI order.
var allSkills = []string{"skill://checkout/SKILL.md", "skill://ops/deploy/SKILL.md", "skill://review/SKILL.md"}

// encoded returns each file's bytes in base64, the form the Python peer
// prints them in.
func encoded(files map[string][]byte) map[string]string {
	out := make(map[string]string, len(files))
	for name, data := range files {
		out[name] = base64.StdEncoding.EncodeToString(data)
	}
	return out
}

// timeout bounds a run whose first uv call downloads Python FastMCP.
func timeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func uvArgs(args ...string) []string {
	return append([]string{"run", "--quiet", "--script", script}, args...)
}

func TestGoClientReadsPythonSkills(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	c, err := client.Connect(ctx, client.Command("uv", uvArgs("serve")...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	entries, err := c.ListSkills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	skill, err := c.ReadSkill(ctx, "skill://review/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	uris := make([]string, 0, len(entries))
	for _, e := range entries {
		uris = append(uris, e.URI)
	}
	slices.Sort(uris)
	if want := []string{"skill://checkout/SKILL.md", "skill://review/SKILL.md"}; !slices.Equal(uris, want) {
		t.Fatalf("listed %q, want %q", uris, want)
	}
	if got, want := encoded(maps.Collect(skill.Files())), encoded(files); !maps.Equal(got, want) {
		t.Fatalf("read %q, want %q", got, want)
	}
}

// pythonDirectoryServer writes the skills below a new directory, with the
// review skill at the top and deploy at ops/deploy, and returns the
// directory for Python's SkillsDirectoryProvider to serve.
func pythonDirectoryServer(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := errors.Join(writeTree(root, "review", files), writeTree(root, "ops/deploy", deployFiles)); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGoClientReadsPythonDirectoryProviderSkills(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	c, err := client.Connect(ctx, client.Command("uv", uvArgs("serve-dir", pythonDirectoryServer(t))...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	entries, err := c.ListSkills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deploy, err := c.ReadSkill(ctx, "skill://ops/deploy/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	uris := make([]string, 0, len(entries))
	for _, e := range entries {
		uris = append(uris, e.URI)
	}
	slices.Sort(uris)
	if want := []string{"skill://ops/deploy/SKILL.md", "skill://review/SKILL.md"}; !slices.Equal(uris, want) {
		t.Fatalf("listed %q, want %q", uris, want)
	}
	if got, want := encoded(maps.Collect(deploy.Files())), encoded(deployFiles); !maps.Equal(got, want) {
		t.Fatalf("read %q, want %q", got, want)
	}
}

func TestGoScanFindsWhatPythonDirectoryProviderServes(t *testing.T) {
	t.Parallel()
	root := pythonDirectoryServer(t)

	found, err := skills.Scan(root)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := slices.Sorted(maps.Keys(found)), []string{"ops/deploy", "review"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// python runs the Python peer with args followed by the path of this test
// binary, which the peer starts as the Go server, and decodes the JSON it
// prints into out.
func python(t *testing.T, out any, args ...string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// G204: every argument is a constant of this test or the path of its
	// own binary.
	cmd := exec.CommandContext(timeout(t), "uv", uvArgs(append(args, self)...)...) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stdout, out); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}
}

func TestPythonClientListsGoSkillsAcrossPages(t *testing.T) {
	t.Parallel()
	var got []string
	python(t, &got, "list")

	if !slices.Equal(got, allSkills) {
		t.Fatalf("listed %q, want %q", got, allSkills)
	}
}

func TestPythonClientReadsGoSkills(t *testing.T) {
	t.Parallel()
	// extension reads the skill through skills/get; manifest reads the
	// _manifest resource, as Python does for a server without the
	// extension.
	// review is added with AddSkill, and deploy is served from a directory
	// by a SkillsDirectoryProvider at a path of two segments.
	skillFiles := map[string]map[string][]byte{
		"skill://review/SKILL.md":     files,
		"skill://ops/deploy/SKILL.md": deployFiles,
	}
	for uri, want := range skillFiles {
		for _, mode := range []string{"extension", "manifest"} {
			t.Run(mode+" "+uri, func(t *testing.T) {
				t.Parallel()
				var got map[string]string
				python(t, &got, "read", uri, mode)

				if !maps.Equal(got, encoded(want)) {
					t.Fatalf("read %q, want %q", got, encoded(want))
				}
			})
		}
	}
}

// TestPythonClientReadsGoDirectories sends resources/directory/read from
// Python's client, which validates each page against its own models. The
// Go server serves one child per page.
func TestPythonClientReadsGoDirectories(t *testing.T) {
	t.Parallel()
	cases := map[string][][3]string{
		"skill://ops": {{"deploy", "inode/directory", "skill://ops/deploy"}},
		"skill://ops/deploy": {
			{"SKILL.md", "text/markdown", "skill://ops/deploy/SKILL.md"},
			{"_manifest", "application/json", "skill://ops/deploy/_manifest"},
			{"scripts", "inode/directory", "skill://ops/deploy/scripts"},
		},
		"skill://review": {
			{"SKILL.md", "text/markdown", "skill://review/SKILL.md"},
			{"_manifest", "application/json", "skill://review/_manifest"},
			{"a+b.md", "text/markdown", "skill://review/a%2Bb.md"},
			{"data.bin", "application/octet-stream", "skill://review/data.bin"},
			{"guide one.md", "text/markdown", "skill://review/guide%20one.md"},
		},
	}
	for uri, want := range cases {
		t.Run(uri, func(t *testing.T) {
			t.Parallel()
			var got [][3]string
			python(t, &got, "directory", uri)

			if !slices.Equal(got, want) {
				t.Fatalf("read %q, want %q", got, want)
			}
		})
	}
}
