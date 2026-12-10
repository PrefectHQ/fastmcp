package fastmcp_test

import (
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestVersionIsSet(t *testing.T) {
	t.Parallel()

	if got := fastmcp.Version(); got == "" {
		t.Fatal("Version() returned an empty string")
	}
}
