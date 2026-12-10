package skills

import (
	"cmp"
	"fmt"
	"mime"
	"path"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ManifestFile is the name of the file, beside SKILL.md, that lists the
// skill's files in the JSON that Python FastMCP's client reads when a
// server does not offer the skills extension. It is served for every
// skill and is not one of the skill's own files.
const ManifestFile = "_manifest"

// FileMIMEType returns the MIME type Python FastMCP gives a skill file:
// the one its extension names, without parameters, or
// application/octet-stream. Python registers .md as text/markdown, which
// not every system's MIME table has.
func FileMIMEType(file string) string {
	ext := path.Ext(file)
	if ext == ".md" {
		return "text/markdown"
	}
	mimeType, _, err := mime.ParseMediaType(mime.TypeByExtension(ext))
	if err != nil {
		return "application/octet-stream"
	}
	return mimeType
}

// ValidateCatalog checks a set of skills keyed by the slash-separated path
// each is served under. A path must be relative, must end with its skill's
// name, and must not lie inside another skill's path, because a skill's
// folder holds everything below it.
func ValidateCatalog(catalog map[string]*Skill) error {
	for p, skill := range catalog {
		if err := validateRelativePath(p); err != nil {
			return err
		}
		if last := p[strings.LastIndex(p, "/")+1:]; last != skill.name {
			return fmt.Errorf("skill path %q must end with the skill's name %q", p, skill.name)
		}
	}
	for p := range catalog {
		if nestedInAny(p, catalog) {
			return fmt.Errorf("skill path %q is nested inside another skill", p)
		}
	}
	return nil
}

// Locate finds the skill that serves uri, a skill:// URI of one of its
// files or of its ManifestFile, and returns the skill's path, the skill,
// and the file's path within it. It reports false when no skill in
// catalog serves uri. The file may not exist in the skill.
func Locate(catalog map[string]*Skill, uri string) (skillPath string, skill *Skill, file string, ok bool) {
	rest, ok := strings.CutPrefix(uri, "skill://")
	if !ok {
		return "", nil, "", false
	}
	decoded := unquote(rest)
	for p, skill := range catalog {
		if file, ok := strings.CutPrefix(decoded, p+"/"); ok {
			return p, skill, file, true
		}
	}
	return "", nil, "", false
}

// ReadDirectory lists the direct children of the directory at uri, in the
// namespace that serving catalog gives: a skill's folder and every folder
// below it, and the folders on the way to it when its path has more than
// one segment. A directory URI has no trailing slash, such as
// skill://review/references. Each child is a resource: a file, whose MIME
// type is [FileMIMEType], or a directory, whose MIME type is
// [DirectoryMIMEType]. The children are in URI order.
//
// The error says why when uri names no directory, such as a file, or is
// not a valid directory URI.
func ReadDirectory(catalog map[string]*Skill, uri string) ([]*mcp.Resource, error) {
	dir, err := directorySegments(uri)
	if err != nil {
		return nil, err
	}
	children := map[string]*mcp.Resource{}
	for p, skill := range catalog {
		prefix := strings.Split(p, "/")
		for _, file := range slices.Concat(skill.paths, []string{ManifestFile}) {
			full := append(slices.Clone(prefix), strings.Split(file, "/")...)
			if len(full) <= len(dir) || !slices.Equal(full[:len(dir)], dir) {
				continue
			}
			name := full[len(dir)]
			childURI := "skill://" + quote(strings.Join(full[:len(dir)+1], "/"))
			if len(full) == len(dir)+1 {
				r := &mcp.Resource{URI: childURI, Name: name, MIMEType: FileMIMEType(file)}
				switch file {
				case "SKILL.md":
					r.Description = skill.description()
				case ManifestFile:
					r.MIMEType = "application/json"
				}
				children[childURI] = r
			} else {
				children[childURI] = &mcp.Resource{URI: childURI, Name: name, MIMEType: DirectoryMIMEType}
			}
		}
	}
	if len(children) == 0 {
		return nil, fmt.Errorf("unknown directory: %s", uri)
	}
	out := make([]*mcp.Resource, 0, len(children))
	for _, r := range children {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *mcp.Resource) int { return cmp.Compare(a.URI, b.URI) })
	return out, nil
}

// directorySegments returns the decoded segments of a directory URI.
func directorySegments(uri string) ([]string, error) {
	rest, ok := strings.CutPrefix(uri, "skill://")
	if !ok || rest == "" || strings.ContainsAny(rest, "?#") {
		return nil, fmt.Errorf("invalid directory URI %q: it must be a skill:// URI without a query or fragment", uri)
	}
	if strings.HasSuffix(rest, "/") {
		return nil, fmt.Errorf("invalid directory URI %q: it must not have a trailing slash", uri)
	}
	// The whole path is decoded before it is split, so an encoded slash
	// separates segments as it does when [Locate] matches a file's URI.
	segments := strings.Split(unquote(rest), "/")
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." {
			return nil, fmt.Errorf("invalid directory URI %q: it has an empty or relative segment", uri)
		}
	}
	return segments, nil
}
