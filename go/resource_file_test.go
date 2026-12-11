package fastmcp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// tree writes files, keyed by slash-separated path, into a new directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFileResourceReads(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"a.txt": "hello", "b.json": `{"a":1}`, "c.bin": "\x00\x01"})
	tests := []struct {
		name string
		file string
		uri  string
		opts []fastmcp.ResourceOption
		want string
	}{
		{"text by default", "a.txt", "file:///a", nil, `{"uri":"file:///a","mimeType":"text/plain","text":"hello"}`},
		{
			"json is text", "b.json", "file:///b",
			[]fastmcp.ResourceOption{fastmcp.MIMEType("application/json")},
			`{"uri":"file:///b","mimeType":"application/json","text":"{\"a\":1}"}`,
		},
		{
			"other types are blobs", "c.bin", "file:///c",
			[]fastmcp.ResourceOption{fastmcp.MIMEType("application/octet-stream")},
			`{"uri":"file:///c","mimeType":"application/octet-stream","blob":"AAE="}`,
		},
		{"page type is text", "a.txt", "ui://page", nil, `{"uri":"ui://page","mimeType":"text/html;profile=mcp-app","text":"hello"}`},
		{
			"MIME parameters and case", "a.txt", "file:///d",
			[]fastmcp.ResourceOption{fastmcp.MIMEType("Text/Markdown; charset=utf-8")},
			`{"uri":"file:///d","mimeType":"Text/Markdown; charset=utf-8","text":"hello"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("files")
			fastmcp.AddFileResource(s, tt.uri, filepath.Join(dir, tt.file), tt.opts...)

			res := readResult(t, connect(t, s), tt.uri)

			if got := wireJSON(t, res.Contents[0]); got != tt.want {
				t.Fatalf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestFileResourceReadsTheCurrentFile(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"a.txt": "one"})
	s := fastmcp.New("files")
	fastmcp.AddFileResource(s, "file:///a", filepath.Join(dir, "a.txt"))
	cs := connect(t, s)
	readResult(t, cs, "file:///a")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := readResult(t, cs, "file:///a").Contents[0].Text; got != "two" {
		t.Fatalf("got %q", got)
	}
}

func TestFileResourceErrorNamesTheFileNotTheCause(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "gone.txt")
	s := fastmcp.New("files", fastmcp.WithMaskErrorDetails())
	fastmcp.AddFileResource(s, "file:///gone", missing)
	fastmcp.AddFileResource(s, "file:///gone.bin", missing, fastmcp.MIMEType("application/octet-stream"))
	cs := connect(t, s)

	for _, uri := range []string{"file:///gone", "file:///gone.bin"} {
		_, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
		if want := "error reading file " + missing; err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Fatalf("%s: got %v, want %s", uri, err, want)
		}
	}
}

func TestRelativePathsPanic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		add  func(*fastmcp.Server)
		want string
	}{
		{
			"file", func(s *fastmcp.Server) { fastmcp.AddFileResource(s, "file:///a", "a.txt") },
			`fastmcp: file resource "file:///a": path "a.txt" must be absolute`,
		},
		{
			"directory", func(s *fastmcp.Server) {
				fastmcp.AddDirectoryResource(s, "file:///d", "docs", fastmcp.DirectoryListing{})
			},
			`fastmcp: directory resource "file:///d": path "docs" must be absolute`,
		},
		{"pattern", func(s *fastmcp.Server) {
			fastmcp.AddDirectoryResource(s, "file:///d", t.TempDir(), fastmcp.DirectoryListing{Pattern: "[a"})
		}, `fastmcp: directory resource "file:///d": pattern "[a": syntax error in pattern`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := panicMessage(func() { tt.add(fastmcp.New("files")) }); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDirectoryResourceLists(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"b.txt": "", "a.go": "", "sub/c.go": "", "sub/deep/d.txt": "", "sub/e.md": ""})
	if err := os.Symlink(filepath.Join(dir, "a.go"), filepath.Join(dir, "link.go")); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	tests := []struct {
		name    string
		listing fastmcp.DirectoryListing
		want    string
	}{
		{"top level", fastmcp.DirectoryListing{}, `["a.go","b.txt","link.go"]`},
		{"pattern", fastmcp.DirectoryListing{Pattern: "*.go"}, `["a.go","link.go"]`},
		{"pattern in a subdirectory", fastmcp.DirectoryListing{Pattern: "sub/*.go"}, `["sub/c.go"]`},
		{"recursive", fastmcp.DirectoryListing{Recursive: true}, `["a.go","b.txt","link.go","sub/c.go","sub/deep/d.txt","sub/e.md"]`},
		{"recursive pattern", fastmcp.DirectoryListing{Recursive: true, Pattern: "*.go"}, `["a.go","link.go","sub/c.go"]`},
		{"recursive path pattern", fastmcp.DirectoryListing{Recursive: true, Pattern: "deep/*.txt"}, `["sub/deep/d.txt"]`},
		{"no match", fastmcp.DirectoryListing{Pattern: "*.rs"}, `[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("files")
			fastmcp.AddDirectoryResource(s, "file:///d", dir, tt.listing)

			content := readResult(t, connect(t, s), "file:///d").Contents[0]

			if got := filesIn(t, content.Text); got != tt.want || content.MIMEType != "application/json" {
				t.Fatalf("got %s (%s), want %s", got, content.MIMEType, tt.want)
			}
		})
	}
}

func filesIn(t *testing.T, text string) string {
	t.Helper()
	var doc struct{ Files []string }
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	return wireJSON(t, doc.Files)
}

func TestDirectoryResourceIsIndentedJSONWithAMIMEOverride(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"a.txt": ""})
	s := fastmcp.New("files")
	fastmcp.AddDirectoryResource(s, "file:///d", dir, fastmcp.DirectoryListing{}, fastmcp.MIMEType("text/plain"))

	got := readResult(t, connect(t, s), "file:///d").Contents[0]

	if want := "{\n  \"files\": [\n    \"a.txt\"\n  ]\n}"; got.Text != want || got.MIMEType != "text/plain" {
		t.Fatalf("got %q (%s)", got.Text, got.MIMEType)
	}
}

func TestDirectoryResourceErrors(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"a.txt": ""})
	tests := []struct {
		name string
		path string
	}{
		{"missing", filepath.Join(dir, "gone")},
		{"a file", filepath.Join(dir, "a.txt")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("files")
			fastmcp.AddDirectoryResource(s, "file:///d", tt.path, fastmcp.DirectoryListing{})

			_, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "file:///d"})

			if want := "error reading directory " + tt.path; err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Fatalf("got %v, want %s", err, want)
			}
		})
	}
}

func TestDirectoryResourceSkipsUnreadableSubdirectories(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"a.txt": "", "locked/b.txt": "", "z/c.txt": ""})
	if err := os.Chmod(filepath.Join(dir, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "locked"), 0o700) }) //nolint:gosec // G302: a directory needs its execute bit back so TempDir can remove it
	if _, err := os.ReadDir(filepath.Join(dir, "locked")); err == nil {
		t.Skip("permissions do not stop this user")
	}
	s := fastmcp.New("files")
	fastmcp.AddDirectoryResource(s, "file:///d", dir, fastmcp.DirectoryListing{Recursive: true})

	content := readResult(t, connect(t, s), "file:///d").Contents[0]

	if got := filesIn(t, content.Text); got != `["a.txt","z/c.txt"]` {
		t.Fatalf("got %s", got)
	}
}

func TestDirectoryResourceFailsWhenTheDirectoryItselfIsUnreadable(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"locked/a.txt": ""})
	locked := filepath.Join(dir, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // G302: see above
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("permissions do not stop this user")
	}
	s := fastmcp.New("files")
	fastmcp.AddDirectoryResource(s, "file:///d", locked, fastmcp.DirectoryListing{Recursive: true})

	_, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "file:///d"})

	if want := "error reading directory " + locked; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestTextFileThatIsNotUTF8FailsTheRead(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"bad.txt": "ok\xffend"})
	s := fastmcp.New("files")
	path := filepath.Join(dir, "bad.txt")
	fastmcp.AddFileResource(s, "file:///bad", path)

	_, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "file:///bad"})

	if want := "error reading file " + path; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("got %v, want %s", err, want)
	}
}
