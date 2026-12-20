package fastmcp_test

import (
	"fmt"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
)

func ExampleVersion() {
	fmt.Println(fastmcp.Version())
	// Output: 0.0.0-dev
}
