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
	"log"
	"maps"
	"os"
	"os/exec"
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
		if err := goServer().Run(context.Background()); err != nil {
			log.Fatal(err)
		}
		return
	}
	os.Exit(m.Run())
}

func goServer() *fastmcp.Server {
	fsys := fstest.MapFS{}
	for name, data := range files {
		fsys["review/"+name] = &fstest.MapFile{Data: data}
	}
	s := fastmcp.New("Go Skills", fastmcp.WithPageSize(1))
	s.AddSkill(skills.Must(skills.FromFS(fsys, "review")))
	s.AddSkill(skills.Must(skills.New("checkout", "Check out a cart.", "Confirm the cart.", nil)))
	return s
}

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

	if want := []string{"skill://checkout/SKILL.md", "skill://review/SKILL.md"}; !slices.Equal(got, want) {
		t.Fatalf("listed %q, want %q", got, want)
	}
}

func TestPythonClientReadsGoSkills(t *testing.T) {
	t.Parallel()
	// extension reads the skill through skills/get; manifest reads the
	// _manifest resource, as Python does for a server without the
	// extension.
	for _, mode := range []string{"extension", "manifest"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var got map[string]string
			python(t, &got, "read", "skill://review/SKILL.md", mode)

			if want := encoded(files); !maps.Equal(got, want) {
				t.Fatalf("read %q, want %q", got, want)
			}
		})
	}
}
