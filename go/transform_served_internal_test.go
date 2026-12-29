package fastmcp

import "testing"

func TestAFailedListHasNoItems(t *testing.T) {
	t.Parallel()
	if got := listedItems(promptLister, nil); got != nil {
		t.Errorf("items = %v, want none", got)
	}
}
