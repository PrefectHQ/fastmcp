package fastmcp_test

import (
	"fmt"
	"slices"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleVersionSpec() {
	spec := fastmcp.VersionSpec{GTE: "1.0", LT: "2.0"}
	for _, v := range []string{"0.9", "v1.0", "1.5rc1", "2.0", "latest"} {
		fmt.Println(v, spec.Matches(v))
	}
	// Output:
	// 0.9 false
	// v1.0 true
	// 1.5rc1 true
	// 2.0 false
	// latest false
}

func ExampleVersionSpec_Matches() {
	spec := fastmcp.VersionSpec{EQ: "v1.0"}
	fmt.Println(spec.Matches("1"))
	fmt.Println(spec.Matches("1.0.1"))
	fmt.Println(spec.Matches(""))
	// Output:
	// true
	// false
	// true
}

func ExampleCompareVersions() {
	versions := []string{"latest", "1.10", "", "1.9", "2.0a1", "1.0"}
	slices.SortFunc(versions, fastmcp.CompareVersions)
	fmt.Printf("%q\n", versions)
	fmt.Println(fastmcp.CompareVersions("v1.0", "1"))
	// Output:
	// ["" "1.0" "1.9" "1.10" "2.0a1" "latest"]
	// 0
}
