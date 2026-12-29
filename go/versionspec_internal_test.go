package fastmcp

import (
	"slices"
	"testing"
)

func TestVersionSpecMatchesVersioned(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		spec    VersionSpec
		version string
		want    bool
	}{
		{"eq skips unversioned", VersionSpec{EQ: "1.0"}, "", false},
		{"range skips unversioned", VersionSpec{GTE: "1.0"}, "", false},
		{"zero skips unversioned", VersionSpec{}, "", false},
		{"eq matches", VersionSpec{EQ: "1.0"}, "1", true},
		{"range matches", VersionSpec{GTE: "1.0", LT: "2.0"}, "1.5", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.spec.matchesVersioned(c.version); got != c.want {
				t.Errorf("%+v.matchesVersioned(%q) = %v, want %v", c.spec, c.version, got, c.want)
			}
		})
	}
}

func TestVersionSpecIsZero(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		spec VersionSpec
		want bool
	}{
		{"zero", VersionSpec{}, true},
		{"gte", VersionSpec{GTE: "1"}, false},
		{"lt", VersionSpec{LT: "1"}, false},
		{"eq", VersionSpec{EQ: "1"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.spec.isZero(); got != c.want {
				t.Errorf("%+v.isZero() = %v, want %v", c.spec, got, c.want)
			}
		})
	}
}

func TestCompareVersionSort(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want int
	}{
		// Python's TestVersionSelectionDeterminism.
		{"1.0", "1", 1},
		{"1", "1.0", -1},
		{"", "", 0},
		{"1.10", "1.9", 1},
		// The version order decides before the raw text does.
		{"2", "10", -1},
		{"v1.0", "1.0", 1},
		{"1.0", "1.0", 0},
	}
	for _, c := range cases {
		t.Run(c.a+" "+c.b, func(t *testing.T) {
			t.Parallel()
			if got := compareVersionSort(c.a, c.b); got != c.want {
				t.Errorf("compareVersionSort(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
			}
		})
	}
}

func TestCompareVersionSortPicksOneSpelling(t *testing.T) {
	t.Parallel()
	forward := []string{"1", "1.0", "0.9", ""}
	reverse := []string{"", "0.9", "1.0", "1"}
	fromForward := slices.MaxFunc(forward, compareVersionSort)
	fromReverse := slices.MaxFunc(reverse, compareVersionSort)
	if fromForward != "1.0" || fromReverse != "1.0" {
		t.Errorf("highest of %q is %q and of %q is %q, want 1.0 for both", forward, fromForward, reverse, fromReverse)
	}
}

func TestCompareVersionSortDescending(t *testing.T) {
	t.Parallel()
	versions := []string{"1", "latest", "2.0", "1.0", "v1.5", "10"}
	slices.SortFunc(versions, func(a, b string) int { return compareVersionSort(b, a) })
	want := []string{"latest", "10", "2.0", "v1.5", "1.0", "1"}
	if !slices.Equal(versions, want) {
		t.Errorf("sorted descending = %q, want %q", versions, want)
	}
}
