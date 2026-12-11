package fastmcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// AddFileResource registers a resource at uri whose contents are the file
// at path, read on every read. Python FastMCP's FileResource is the model.
//
// The path must be absolute, because a relative one would depend on the
// directory the server started in. The MIME type, which [MIMEType]
// replaces, is text/plain, or [MIMETypeApp] at a ui:// URI. A file with a
// text MIME type is sent as text and any other file as a blob. A text type
// is one that starts with "text/", or that is JSON, XML, or JavaScript, so
// that application/json and an +json type are text, which Python sends as a
// blob unless its is_binary is false. A file that cannot be read fails the
// read with a message that names the file but not the cause, which the
// server logs.
//
// AddFileResource panics when path is not absolute, and for the reasons
// [AddResource] does.
func AddFileResource(s *Server, uri, path string, opts ...ResourceOption) {
	if !filepath.IsAbs(path) {
		panic(fmt.Sprintf("fastmcp: file resource %q: path %q must be absolute", uri, path))
	}
	mimeType := newResourceConfig(opts).mimeType
	if mimeType == "" {
		mimeType = "text/plain"
		if isAppURI(uri) {
			mimeType = MIMETypeApp
		}
	}
	opts = append(slices.Clone(opts), MIMEType(mimeType))
	read := func() ([]byte, error) {
		data, err := os.ReadFile(path) //nolint:gosec // G304: the server author chose this path, not the client
		if err != nil {
			s.logger().Warn("fastmcp: reading a file resource failed", "uri", uri, "path", path, "error", err)
			return nil, Errorf("error reading file %s", path)
		}
		return data, nil
	}
	if isTextMIME(mimeType) {
		AddResource(s, uri, func(context.Context) (string, error) {
			data, err := read()
			// Python's read_text raises on bytes that are not UTF-8, and
			// JSON encoding would replace them without a word.
			if err == nil && !utf8.Valid(data) {
				s.logger().Warn("fastmcp: a file resource is not UTF-8 text", "uri", uri, "path", path)
				err = Errorf("error reading file %s", path)
			}
			return string(data), err
		}, opts...)
		return
	}
	AddResource(s, uri, func(context.Context) ([]byte, error) { return read() }, opts...)
}

// isTextMIME reports whether contents of this MIME type are sent as text.
func isTextMIME(mimeType string) bool {
	base, _, _ := strings.Cut(mimeType, ";")
	base = strings.ToLower(strings.TrimSpace(base))
	return strings.HasPrefix(base, "text/") ||
		strings.HasSuffix(base, "json") || strings.HasSuffix(base, "xml") ||
		base == "application/javascript"
}

// A DirectoryListing says which files [AddDirectoryResource] lists.
type DirectoryListing struct {
	// Recursive lists files in subdirectories too.
	Recursive bool
	// Pattern keeps the files whose path below the directory matches it,
	// with the syntax of [path.Match]: "*.go" keeps the Go files, and
	// "docs/*.md" the Markdown files in docs. When Recursive is set, a
	// pattern matches the end of a path, so "*.go" keeps Go files at any
	// depth. An empty Pattern keeps every file. It has no "**".
	Pattern string
}

// AddDirectoryResource registers a resource at uri whose contents are the
// list of files in the directory dir, as JSON of the form
// {"files": ["a.txt", "sub/b.txt"]}. Each name is relative to dir and uses
// forward slashes, and the names are sorted. Only files are listed, not
// directories, and the list is made on every read. Python FastMCP's
// DirectoryResource is the model.
//
// The MIME type is application/json unless [MIMEType] sets another. A
// directory that is missing or cannot be read fails the read with a
// message that names it but not the cause, which the server logs.
//
// AddDirectoryResource panics when dir is not absolute, when
// listing.Pattern is malformed, and for the reasons [AddResource] does.
func AddDirectoryResource(s *Server, uri, dir string, listing DirectoryListing, opts ...ResourceOption) {
	if !filepath.IsAbs(dir) {
		panic(fmt.Sprintf("fastmcp: directory resource %q: path %q must be absolute", uri, dir))
	}
	if _, err := path.Match(listing.Pattern, ""); err != nil {
		panic(fmt.Sprintf("fastmcp: directory resource %q: pattern %q: %v", uri, listing.Pattern, err))
	}
	opts = append([]ResourceOption{MIMEType("application/json")}, opts...)
	AddResource(s, uri, func(context.Context) (string, error) {
		files, err := listFiles(dir, listing)
		if err != nil {
			s.logger().Warn("fastmcp: listing a directory resource failed", "uri", uri, "path", dir, "error", err)
			return "", Errorf("error reading directory %s", dir)
		}
		out, _ := json.MarshalIndent(map[string][]string{"files": files}, "", "  ")
		return string(out), nil
	}, opts...)
}

// listFiles returns the sorted slash-separated paths below dir of its
// files that the listing keeps.
func listFiles(dir string, listing DirectoryListing) ([]string, error) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, cmp.Or(err, fmt.Errorf("%s is not a directory", dir))
	}
	root := os.DirFS(dir)
	var names []string
	if listing.Recursive {
		err := fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil && name == ".":
				return err
			case err != nil:
				// Python's rglob skips a subdirectory it cannot read and
				// lists the rest.
				return nil //nolint:nilerr // skipping the unreadable entry is the point
			case !entry.IsDir() && listing.matches(name):
				names = append(names, name)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		// The pattern was checked at registration, so Glob cannot fail.
		names, _ = fs.Glob(root, cmp.Or(listing.Pattern, "*"))
	}
	files := []string{}
	for _, name := range names {
		// A symbolic link to a file is a file, as Python's is_file says.
		if info, err := fs.Stat(root, name); err == nil && info.Mode().IsRegular() {
			files = append(files, name)
		}
	}
	slices.Sort(files)
	return files, nil
}

// matches reports whether a recursive listing keeps the file at name, a
// slash separated path below the directory.
func (l DirectoryListing) matches(name string) bool {
	pattern := cmp.Or(l.Pattern, "*")
	// Python's rglob matches a pattern against the end of the path.
	for {
		if ok, _ := path.Match(pattern, name); ok {
			return true
		}
		_, rest, found := strings.Cut(name, "/")
		if !found {
			return false
		}
		name = rest
	}
}
