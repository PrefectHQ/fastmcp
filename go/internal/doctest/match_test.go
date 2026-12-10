package doctest_test

import (
	"reflect"
	"strings"
	"testing"
)

// The checks in this package are only as good as their matching, so these
// tests pin down what counts as a copy.

func TestContains(t *testing.T) {
	t.Parallel()
	src := strings.Split("func f() {\n\tx := 1\n\n\tif x > 0 {\n\t\ty()\n\t}\n}", "\n")
	cases := []struct {
		name string
		want string
		ok   bool
	}{
		{"whole function", "func f() {\n\tx := 1\n\n\tif x > 0 {\n\t\ty()\n\t}\n}", true},
		{"body dedented one tab", "x := 1\n\nif x > 0 {\n\ty()\n}", true},
		{"inner block dedented two tabs", "y()", true},
		{"changed line", "x := 2", false},
		{"lines out of order", "if x > 0 {\nx := 1", false},
		{"block that leaves its indentation", "y()\n}", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := contains(src, dedent(strings.Split(c.want, "\n"))); got != c.ok {
				t.Errorf("contains = %v, want %v", got, c.ok)
			}
		})
	}
}

func TestFencedBlocks(t *testing.T) {
	t.Parallel()
	text := "# Page\n\n```go\nfmt.Println()\n```\n\n- item\n\n  ```go nocheck\n  x := 1\n  ```\n\n```sh\ngo test\n```\n"

	got := fencedBlocks("page.md", text)

	want := []block{
		{file: "page.md", line: 3, info: "go", lines: []string{"fmt.Println()"}},
		{file: "page.md", line: 9, info: "go nocheck", lines: []string{"x := 1"}},
		{file: "page.md", line: 13, info: "sh", lines: []string{"go test"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
