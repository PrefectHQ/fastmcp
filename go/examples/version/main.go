// Command version prints the release of the fastmcp module it was built
// with.
//
// Run it from the repository root:
//
//	go run ./examples/version
package main

import (
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func main() {
	fmt.Println("fastmcp", fastmcp.Version())
}
