package fastmcp_test

import (
	"errors"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestErrorfFormatsTheMessage(t *testing.T) {
	t.Parallel()
	err := fastmcp.Errorf("note %s not found", "7")

	if got := err.Error(); got != "note 7 not found" {
		t.Fatalf("got %q", got)
	}
}

func TestErrorfWrapsWithW(t *testing.T) {
	t.Parallel()
	err := fastmcp.Errorf("note 7: %w", fastmcp.ErrNotFound)

	if !errors.Is(err, fastmcp.ErrNotFound) {
		t.Fatalf("%v does not wrap ErrNotFound", err)
	}
}
