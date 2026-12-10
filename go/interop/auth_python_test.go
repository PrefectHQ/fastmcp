//go:build interop

package interop_test

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

// TestPythonStillJudgesTheAuthVectorsAsRecorded runs the tokens, requests,
// and introspection responses in auth/testdata through Python FastMCP
// again. The auth package's tests replay those vectors against Go, so the
// two ports agree only while Python's verdicts still match the recorded
// ones. When this fails, regenerate the vectors with the script's generate
// command and fix what the auth tests then report.
func TestPythonStillJudgesTheAuthVectorsAsRecorded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", "testdata/jwt_vectors.py", "check", "../auth/testdata")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
