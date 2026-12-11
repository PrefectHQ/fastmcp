package fastmcp_test

import (
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type versionComparison struct {
	a, b string
	want int
}

// The orderings packaging documents, from PEP 440's examples, each listed
// as a pair in ascending order.
var pep440Orderings = []versionComparison{
	{"1.0.dev456", "1.0a1", -1},
	{"1.0a1", "1.0a2.dev456", -1},
	{"1.0a2.dev456", "1.0a12.dev456", -1},
	{"1.0a12.dev456", "1.0a12", -1},
	{"1.0a12", "1.0b1.dev456", -1},
	{"1.0b1.dev456", "1.0b2", -1},
	{"1.0b2", "1.0b2.post345.dev456", -1},
	{"1.0b2.post345.dev456", "1.0b2.post345", -1},
	{"1.0b2.post345", "1.0rc1.dev456", -1},
	{"1.0rc1.dev456", "1.0rc1", -1},
	{"1.0rc1", "1.0", -1},
	{"1.0", "1.0+abc.5", -1},
	{"1.0+abc.5", "1.0+abc.7", -1},
	{"1.0+abc.7", "1.0+5", -1},
	{"1.0+5", "1.0.post456.dev34", -1},
	{"1.0.post456.dev34", "1.0.post456", -1},
	{"1.0.post456", "1.0.15", -1},
	{"1.0.15", "1.1.dev1", -1},
	{"1.0.dev0", "1.0a1", -1},
	{"1.0a1", "1.0b1", -1},
	{"1.0b1", "1.0rc1", -1},
	{"1.0", "1.0.post1", -1},
	{"1.0.post1.dev0", "1.0.post1", -1},
	{"1.9", "1.10", -1},
	{"2.0", "1!0.1", -1},
	{"1.0+abc", "1.0+abc.1", -1},
	{"1.0+abc", "1.0+1", -1},
	{"1.0+1", "1.0+2", -1},
	{"1.0+2", "1.0+10", -1},
	{"1.0+abc", "1.0+abe", -1},
	{"1.0.dev1", "1.0.dev2", -1},
	{"1.0rc1", "1.0rc1.post1", -1},
	{"99999999999999999999", "100000000000000000000", -1},
}

// Different spellings packaging normalizes to one version.
var pep440Equalities = []versionComparison{
	{"1.0", "1.0.0", 0},
	{"1", "1.0.0.0", 0},
	{"0", "0.0", 0},
	{"0!1.0", "1.0", 0},
	{"01.002", "1.2", 0},
	{"1.0alpha1", "1.0a1", 0},
	{"1.0-a.1", "1.0a1", 0},
	{"1.0beta2", "1.0b2", 0},
	{"1.0c1", "1.0rc1", 0},
	{"1.0pre1", "1.0rc1", 0},
	{"1.0preview1", "1.0rc1", 0},
	{"1.0a", "1.0a0", 0},
	{"1.0-1", "1.0.post1", 0},
	{"1.0rev1", "1.0.post1", 0},
	{"1.0r1", "1.0.post1", 0},
	{"1.0_post_1", "1.0.post1", 0},
	{"1.0post", "1.0.post0", 0},
	{"1.0dev", "1.0.dev0", 0},
	{"1.0-dev-3", "1.0.dev3", 0},
	{"1.0+ABC", "1.0+abc", 0},
	{"1.0+abc-1_2", "1.0+abc.1.2", 0},
	{"1.0+01", "1.0+1", 0},
	{"1.0RC1", "1.0rc1", 0},
	{"V1.0", "1.0", 0},
	{" 1.0\n", "1.0", 0},
	{"\x1c1.0　", "1.0", 0},
}

func TestCompareVersionsFollowsPEP440(t *testing.T) {
	t.Parallel()
	cases := append(append([]versionComparison{}, pep440Orderings...), pep440Equalities...)
	for _, c := range cases {
		t.Run(c.a+" vs "+c.b, func(t *testing.T) {
			t.Parallel()
			if got := fastmcp.CompareVersions(c.a, c.b); got != c.want {
				t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
			}
			if got := fastmcp.CompareVersions(c.b, c.a); got != -c.want {
				t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	t.Parallel()
	cases := []versionComparison{
		// Python's TestVersionKey and TestVersionFunctions.
		{"", "1.0", -1},
		{"", "0.1", -1},
		{"", "anything", -1},
		{"", "", 0},
		{"1.0", "2.0", -1},
		{"1.0", "1.1", -1},
		{"2", "10", -1},
		{"1.0", "1.0", 0},
		{"v1.0", "1.0", 0},
		{"v1.0", "v2.0", -1},
		{"2024-01-01", "2025-01-01", -1},
		{"alpha", "beta", -1},
		{"1.0", "not-semver", -1},
		{"999.0", "aaa", -1},
		// Python strips every leading lowercase "v" before parsing.
		{"vvv2", "2", 0},
		{"v 2", "2", 0},
		// A string that does not parse compares by its original text.
		{"latest", "latest", 0},
		{"latest", "LATEST", 1},
		{"v", "vv", -1},
		{"vfoo", "foo", 1},
		// Strings a looser parser would accept but packaging rejects.
		{"1.0", "1..0", -1},
		{"1.0", "1.0+", -1},
		{"1.0", "1.0+a..b", -1},
		{"1.0", "1.0-", -1},
		{"1.0", "1!", -1},
		{"1.0", "1.0K", -1},
		{"1.0", "1.0+K", -1},
		{"1.0", "١", -1},
		{"1.0", "1.0 1", -1},
		{"1.0", "vv1.0 ", 0},
		{"1.0", " vv1.0", -1},
	}
	for _, c := range cases {
		t.Run(c.a+" vs "+c.b, func(t *testing.T) {
			t.Parallel()
			if got := fastmcp.CompareVersions(c.a, c.b); got != c.want {
				t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
			}
			if got := fastmcp.CompareVersions(c.b, c.a); got != -c.want {
				t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
			}
		})
	}
}

func TestVersionSpecMatches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		spec    fastmcp.VersionSpec
		version string
		want    bool
	}{
		{"eq exact", fastmcp.VersionSpec{EQ: "1.0"}, "1.0", true},
		{"eq other", fastmcp.VersionSpec{EQ: "1.0"}, "2.0", false},
		{"eq v prefix on spec", fastmcp.VersionSpec{EQ: "v1.0"}, "1.0", true},
		{"eq v prefix on version", fastmcp.VersionSpec{EQ: "1.0"}, "v1.0", true},
		{"eq v prefix on both", fastmcp.VersionSpec{EQ: "v2.3"}, "v2.3", true},
		{"eq 1.0 matches 1", fastmcp.VersionSpec{EQ: "1.0"}, "1", true},
		{"eq 1 matches 1.0", fastmcp.VersionSpec{EQ: "1"}, "1.0", true},
		{"eq 1.0 matches 1.0.0", fastmcp.VersionSpec{EQ: "1.0"}, "1.0.0", true},
		{"eq 1.0 not 1.0.1", fastmcp.VersionSpec{EQ: "1.0"}, "1.0.1", false},
		{"eq string exact", fastmcp.VersionSpec{EQ: "latest"}, "latest", true},
		{"eq string is case sensitive", fastmcp.VersionSpec{EQ: "latest"}, "LATEST", false},
		{"eq date", fastmcp.VersionSpec{EQ: "2024-01-01"}, "2024-01-01", true},
		{"eq other date", fastmcp.VersionSpec{EQ: "2024-01-01"}, "2024-01-02", false},
		{"eq ignores range", fastmcp.VersionSpec{EQ: "5.0", LT: "2.0"}, "5.0", true},
		{"eq unversioned", fastmcp.VersionSpec{EQ: "1.0"}, "", true},
		{"gte below", fastmcp.VersionSpec{GTE: "v2"}, "v1", false},
		{"gte equal", fastmcp.VersionSpec{GTE: "v2"}, "v2", true},
		{"gte above", fastmcp.VersionSpec{GTE: "v2"}, "v3", true},
		{"range below", fastmcp.VersionSpec{GTE: "v1", LT: "v3"}, "v0", false},
		{"range low end", fastmcp.VersionSpec{GTE: "v1", LT: "v3"}, "v1", true},
		{"range inside", fastmcp.VersionSpec{GTE: "v1", LT: "v3"}, "v2", true},
		{"range high end", fastmcp.VersionSpec{GTE: "v1", LT: "v3"}, "v3", false},
		{"lt string above every PEP 440 version", fastmcp.VersionSpec{LT: "2.0"}, "latest", false},
		{"gte PEP 440 below every string", fastmcp.VersionSpec{GTE: "2.0"}, "latest", true},
		{"range unversioned", fastmcp.VersionSpec{GTE: "1.0", LT: "3.0"}, "", true},
		{"lt unversioned", fastmcp.VersionSpec{LT: "5.0"}, "", true},
		{"gte unversioned", fastmcp.VersionSpec{GTE: "1.0"}, "", true},
		{"zero", fastmcp.VersionSpec{}, "anything", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.spec.Matches(c.version); got != c.want {
				t.Errorf("%+v.Matches(%q) = %v, want %v", c.spec, c.version, got, c.want)
			}
		})
	}
}
