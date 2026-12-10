package storetest_test

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/storetest"
)

// Run checks a store from a test function. This one checks the in-memory
// store; a store in another package passes its own constructor.
func ExampleRun() {
	testMemory := func(t *testing.T) { //nolint:thelper // a test function, which an example cannot declare
		storetest.Run(t, func(*testing.T) store.Store { return store.NewMemory() })
	}
	_ = testMemory
}
