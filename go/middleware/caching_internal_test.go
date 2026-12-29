package middleware

import (
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestIndexRefreshesAnEntryWrittenTwice(t *testing.T) {
	t.Parallel()
	m := NewResponseCachingMiddleware(ResponseCachingOptions{MaxEntries: 2})
	for _, key := range []string{"first", "second", "first", "third"} {
		m.put(t.Context(), m.listTools, key, struct{}{})
	}
	_, found, err := m.store.Get(t.Context(), m.listTools.collection, "second")
	if err != nil || found {
		t.Fatalf("oldest entry present %v, %v", found, err)
	}
}

func TestVersionSelectorsAreCanonical(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		meta mcp.Meta
		want string
	}{
		"none":        {nil, ""},
		"no version":  {mcp.Meta{"fastmcp": map[string]any{}}, ""},
		"null":        {mcp.Meta{"fastmcp": map[string]any{"version": nil}}, ""},
		"string":      {mcp.Meta{"fastmcp": map[string]any{"version": "1"}}, `"1"`},
		"range order": {mcp.Meta{"fastmcp": map[string]any{"version": map[string]any{"lt": "3", "gte": "1"}}}, `{"gte":"1","lt":"3"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := versionSelector(c.meta); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestCanonicalArgumentsRefuseWhatIsNotJSON(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"": true, "  ": true, `{"a":1}`: true, `{`: false} {
		if _, ok := canonicalArguments([]byte(raw)); ok != want {
			t.Errorf("%q: got %v", raw, ok)
		}
	}
}

func TestCanonicalJSONFallsBackForAValueThatDoesNotEncode(t *testing.T) {
	t.Parallel()
	if got := canonicalJSON(func() {}); got == "" {
		t.Fatal("empty")
	}
}

func TestArgumentKeyPreservesOrderForCaseInsensitiveFields(t *testing.T) {
	t.Parallel()
	first, _ := canonicalArguments([]byte(`{"n":1,"N":2}`))
	second, _ := canonicalArguments([]byte(`{"N":2,"n":1}`))
	if first == second {
		t.Fatal("requests with different decoded field values shared a key")
	}
}

func TestNegativeCacheLimitsUseTheBoundedDefaults(t *testing.T) {
	t.Parallel()
	m := NewResponseCachingMiddleware(ResponseCachingOptions{MaxEntries: -1, MaxItemSize: -1})
	ctx := t.Context()
	for i := range defaultMaxEntries + 1 {
		m.put(ctx, m.listTools, strconv.Itoa(i), struct{}{})
	}
	_, found, err := m.store.Get(ctx, m.listTools.collection, "0")
	if err != nil || found {
		t.Errorf("oldest entry present %v, %v", found, err)
	}
	m.put(ctx, m.callTool, "large", map[string]string{"data": strings.Repeat("x", defaultItemSize)})
	_, found, err = m.store.Get(ctx, m.callTool.collection, "large")
	if err != nil || found {
		t.Errorf("oversized entry present %v, %v", found, err)
	}
}

func TestArgumentKeysCanonicalizeDistinctObjectMembers(t *testing.T) {
	t.Parallel()
	first, _ := canonicalArguments([]byte(`{"nested":[{"b":2,"a":1}],"empty":[]}`))
	second, _ := canonicalArguments([]byte(`{"empty":[],"nested":[{"a":1,"b":2}]}`))
	if first != second {
		t.Fatal("reordering distinct members changed the key")
	}
}

func TestNestedCaseAliasesPreserveMemberOrder(t *testing.T) {
	t.Parallel()
	first, _ := canonicalArguments([]byte(`{"records":[{"K":1,"K":2}]}`))
	second, _ := canonicalArguments([]byte(`{"records":[{"K":2,"K":1}]}`))
	if first == second {
		t.Fatal("Unicode case aliases shared a key across different assignments")
	}
}
