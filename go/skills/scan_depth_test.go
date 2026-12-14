package skills_test

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// SetMaxStack affects the whole process and exceeding it is fatal. Run
// only the scan in a child so fixture creation and cleanup can recurse.
func TestScanDeepFolders(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat("d/", 300)
	for _, tc := range []struct{ name, folder, file string }{
		{"discovery", deep + "review", "notes.md"},
		{"contents", "review", deep + "notes.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if root := os.Getenv("FASTMCP_TEST_DEEP_SKILLS"); root != "" {
				previous := debug.SetMaxStack(32 << 10)
				defer debug.SetMaxStack(previous)
				found, err := skills.Scan(root)
				if err != nil {
					t.Fatal(err)
				}
				skill, ok := found[tc.folder]
				if !ok || len(found) != 1 {
					t.Fatalf("expected only %q, got %v", tc.folder, found)
				}
				if got := string(maps.Collect(skill.Files())[tc.file]); got != "notes" {
					t.Fatalf("file contents = %q", got)
				}
				return
			}
			root := tree(t, map[string]string{
				tc.folder + "/SKILL.md":   skillFile("review"),
				tc.folder + "/" + tc.file: "notes",
			})
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestScanDeepFolders$/^"+tc.name+"$") //nolint:gosec // G204: rerun this test binary with a fixed subtest name.
			cmd.Env = append(os.Environ(), "FASTMCP_TEST_DEEP_SKILLS="+root)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}
