package doctest_test

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// pages are the documentation pages, in the order llms.txt lists them.
var pages = []string{
	"quickstart.md",
	"tools.md",
	"resources.md",
	"prompts.md",
	"skills.md",
	"context.md",
	"elicitation.md",
	"apps.md",
	"running.md",
	"server-cards.md",
	"auth.md",
	"oauth.md",
	"providers.md",
	"visibility.md",
	"sessions.md",
	"auth-checks.md",
	"middleware.md",
	"telemetry.md",
	"extending.md",
	"proxy.md",
	"openapi.md",
	"events.md",
	"tasks.md",
	"transforms.md",
	"storage.md",
	"client.md",
	"testing.md",
	"protocol.md",
}

var frontMatter = regexp.MustCompile(`\A---\ntitle: \S.*\ndescription: \S.*\n---\n`)

// TestPagesHaveFrontMatter checks the title and description that llms.txt
// and a future docs site read from each page.
func TestPagesHaveFrontMatter(t *testing.T) {
	t.Parallel()
	for _, page := range pages {
		t.Run(page, func(t *testing.T) {
			t.Parallel()
			data, err := fs.ReadFile(module, "docs/"+page)
			if err != nil {
				t.Fatal(err)
			}
			if !frontMatter.Match(data) {
				t.Errorf("docs/%s does not start with title and description front matter", page)
			}
		})
	}
}

// TestLLMsTxtListsEveryPage checks that the index coding agents read links
// every page, and only pages that exist.
func TestLLMsTxtListsEveryPage(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(module, "docs/llms.txt")
	if err != nil {
		t.Fatal(err)
	}
	var linked []string
	for _, m := range regexp.MustCompile(`\]\(([a-z-]+\.md)\)`).FindAllStringSubmatch(string(data), -1) {
		linked = append(linked, m[1])
	}
	if strings.Join(linked, " ") != strings.Join(pages, " ") {
		t.Errorf("llms.txt links %v, want %v", linked, pages)
	}
}

// TestPagesAreTheDocs checks that no page exists without being in pages,
// so llms.txt cannot miss one.
func TestPagesAreTheDocs(t *testing.T) {
	t.Parallel()
	found, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range found {
		if name := filepath.Base(f); name != "README.md" {
			names = append(names, name)
		}
	}
	want := append([]string(nil), pages...)
	slices.Sort(want)
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("docs/ has %v, want %v", names, want)
	}
}
