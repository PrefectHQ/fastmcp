package fastmcp

import (
	"slices"
	"testing"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// sized returns the entry of a skill at uri whose files promise sizes.
func sized(uri string, sizes ...int64) skills.Entry {
	e := skills.Entry{URI: uri}
	for _, size := range sizes {
		e.Resources = append(e.Resources, skills.Resource{Size: size})
	}
	return e
}

func TestAProxyReadsTheBackendSkillsThatFitItsLimits(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		entries  []skills.Entry
		maxCount int
		maxBytes int64
		want     []string
	}{
		"all fit":                   {[]skills.Entry{sized("a", 4), sized("b", 3, 3)}, 2, 10, []string{"a", "b"}},
		"past the bytes left":       {[]skills.Entry{sized("a", 4), sized("b", 7), sized("c", 6)}, 3, 10, []string{"a", "c"}},
		"past the number of skills": {[]skills.Entry{sized("a", 1), sized("b", 1), sized("c", 1)}, 2, 10, []string{"a", "b"}},
		"too many files":            {[]skills.Entry{sized("a", make([]int64, maxProxySkillFiles+1)...), sized("b", 1)}, 2, 10, []string{"b"}},
		"too many bytes in one":     {[]skills.Entry{sized("a", maxProxySkillBytes, 1), sized("b", 1)}, 2, 1 << 40, []string{"b"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, e := range budgetSkills(tc.entries, tc.maxCount, tc.maxBytes) {
				got = append(got, e.URI)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v", got)
			}
		})
	}
}
