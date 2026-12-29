//go:build interop

package openapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestLivePythonListings compares the same document through a client of
// each server. This catches changes in Python's defaults between fixture
// generation and an interop run.
func TestLivePythonListings(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "uv", "run", "--script", "testdata/golden.py", "--list")
	cmd.Stdin = strings.NewReader(petsDoc)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("listing Python components: %v\n%s", err, &stderr)
	}
	var python map[string]any
	if err := json.Unmarshal(raw, &python); err != nil {
		t.Fatal(err)
	}
	goListings := normalized(listed(t, []byte(petsDoc)))
	if want := normalized(python); !reflect.DeepEqual(goListings, want) {
		t.Errorf("Go lists %v, Python lists %v", goListings, want)
	}
}
