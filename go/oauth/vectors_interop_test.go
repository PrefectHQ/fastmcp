//go:build interop

package oauth_test

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

// TestPythonVectorsAreCurrent asks Python FastMCP and the MCP SDK for every
// answer the vector tests replay, and fails when one differs from the
// committed vectors, so a change on the Python side shows up here.
func TestPythonVectorsAreCurrent(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", "testdata/vectors.py", "check", "testdata")
	cmd.Stderr = t.Output()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
