package transform

import (
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tick returns a clock that moves on by step each time it is read.
func tick(step time.Duration) func() time.Time {
	now := time.Unix(0, 0)
	return func() time.Time {
		now = now.Add(step)
		return now
	}
}

func TestARegexSearchStopsAtItsBudget(t *testing.T) {
	t.Parallel()
	tools := []*mcp.Tool{{Name: "aa"}, {Name: "ab"}, {Name: "ac"}, {Name: "ad"}}
	cases := map[string]struct {
		step     time.Duration
		maxBytes int
		want     int
	}{
		"within both":   {time.Millisecond, 100, 4},
		"out of time":   {400 * time.Millisecond, 100, 2},
		"out of text":   {time.Millisecond, 5, 2},
		"stops at once": {2 * time.Second, 100, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSearch(SearchOptions{})
			s.now, s.maxBytes = tick(c.step), c.maxBytes

			if got := s.regexMatches(tools, "a", 10); len(got) != c.want {
				t.Fatalf("got %d tools, want %d", len(got), c.want)
			}
		})
	}
}
