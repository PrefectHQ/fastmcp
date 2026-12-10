package doctest_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// root is the module root, relative to this package's directory, where go
// test runs.
const root = "../.."

// module is the module's files. Reading through it keeps every path the
// tests open inside the module.
var module = os.DirFS(root)

// maxOptOuts caps the Go blocks marked "go nocheck". An opted-out block is
// not compiled anywhere, so each one is a place the docs can drift from the
// API.
const maxOptOuts = 2

// docSources are the Markdown files and directories whose Go blocks must
// be compiled code.
var docSources = []string{"README.md", "docs", "skills"}

// block is one fenced code block in a Markdown file.
type block struct {
	file  string
	line  int
	info  string
	lines []string
}

// fencedBlocks returns the fenced code blocks of the Markdown in text. A
// fence may be indented, as inside a list item; that indentation is
// removed from the block's lines.
func fencedBlocks(file, text string) []block {
	var blocks []block
	var cur *block
	var indent string
	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if cur == nil {
			if strings.HasPrefix(trimmed, "```") {
				indent = line[:len(line)-len(trimmed)]
				cur = &block{file: file, line: i + 1, info: strings.TrimSpace(trimmed[3:])}
			}
			continue
		}
		if strings.TrimSpace(line) == "```" {
			blocks = append(blocks, *cur)
			cur = nil
			continue
		}
		cur.lines = append(cur.lines, strings.TrimPrefix(line, indent))
	}
	return blocks
}

// goBlocks returns every Go block in the given Markdown files of the
// module and in the Markdown files under the given directories.
func goBlocks(t *testing.T, dirs ...string) []block {
	t.Helper()
	var blocks []block
	for _, dir := range dirs {
		err := fs.WalkDir(module, dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
				return err
			}
			data, err := fs.ReadFile(module, path)
			if err != nil {
				return err
			}
			for _, b := range fencedBlocks(path, string(data)) {
				if b.info == "go" || strings.HasPrefix(b.info, "go ") {
					blocks = append(blocks, b)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return blocks
}

// compiledSources returns the lines of every file a docs block may copy
// from: the example_*_test.go files, whose Examples run with go test, and
// the Go files under examples/, which build and have their own tests.
func compiledSources(t *testing.T) map[string][]string {
	t.Helper()
	sources := map[string][]string{}
	err := fs.WalkDir(module, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != "." {
			return fs.SkipDir
		}
		name := d.Name()
		inExamples := strings.HasPrefix(path, "examples/")
		isExample := strings.HasPrefix(name, "example_") && strings.HasSuffix(name, "_test.go")
		if d.IsDir() || filepath.Ext(name) != ".go" || !inExamples && !isExample {
			return nil
		}
		data, err := fs.ReadFile(module, path)
		if err != nil {
			return err
		}
		sources[path] = trimRight(strings.Split(string(data), "\n"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

func trimRight(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimRight(l, " \t\r")
	}
	return out
}

// dedent removes the leading tabs that every non-blank line shares.
func dedent(lines []string) []string {
	common := -1
	for _, l := range lines {
		if l == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, "\t"))
		if common < 0 || n < common {
			common = n
		}
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if l != "" {
			out[i] = l[max(common, 0):]
		}
	}
	return out
}

// contains reports whether want appears as consecutive lines of src, after
// removing the same number of leading tabs from each of those lines.
func contains(src, want []string) bool {
	for depth := range 6 {
		prefix := strings.Repeat("\t", depth)
		shifted := make([]string, len(src))
		for i, l := range src {
			switch {
			case l == "":
				shifted[i] = ""
			case strings.HasPrefix(l, prefix):
				shifted[i] = l[depth:]
			default:
				// A line indented less than depth cannot be part of a
				// block copied at this depth.
				shifted[i] = "\x00"
			}
		}
		for start := 0; start+len(want) <= len(shifted); start++ {
			if slices.Equal(shifted[start:start+len(want)], want) {
				return true
			}
		}
	}
	return false
}

// TestGoBlocksAreCompiledCode keeps the Go in the README, the docs, and
// the skill identical to code that compiles and runs, so a reader never
// copies an example that no longer works.
func TestGoBlocksAreCompiledCode(t *testing.T) {
	t.Parallel()
	sources := compiledSources(t)
	for _, b := range goBlocks(t, docSources...) {
		if b.info == "go nocheck" {
			continue
		}
		want := dedent(trimRight(b.lines))
		found := false
		for _, src := range sources {
			if contains(src, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s:%d: the Go block is not a copy of code in an example_*_test.go file or in examples/", b.file, b.line)
		}
	}
}

func TestGoBlockOptOutsAreCapped(t *testing.T) {
	t.Parallel()
	var optOuts []string
	for _, b := range goBlocks(t, docSources...) {
		if b.info == "go nocheck" {
			optOuts = append(optOuts, b.file)
		}
	}
	if len(optOuts) > maxOptOuts {
		t.Errorf("%d Go blocks are marked nocheck, more than the %d allowed: %v", len(optOuts), maxOptOuts, optOuts)
	}
}

func TestGoBlockInfoStringsAreKnown(t *testing.T) {
	t.Parallel()
	for _, b := range goBlocks(t, docSources...) {
		if b.info != "go" && b.info != "go nocheck" {
			t.Errorf("%s:%d: unknown info string %q; use go or go nocheck", b.file, b.line, b.info)
		}
	}
}
