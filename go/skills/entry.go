package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// FromEntry rebuilds a skill from a skills/get entry and the bytes read
// from each of its resources, keyed by resource URI. Every file must have
// the size and digest the entry promised, and the frontmatter parsed from
// SKILL.md must equal the entry's, as Python FastMCP's read_skill requires.
func FromEntry(e Entry, files map[string][]byte) (*Skill, error) {
	paths, err := validateEntry(e)
	if err != nil {
		return nil, err
	}
	contents := make(map[string][]byte, len(paths))
	for i, r := range e.Resources {
		content, ok := files[r.URI]
		if !ok {
			return nil, fmt.Errorf("skill file %q was not provided", paths[i])
		}
		if int64(len(content)) != r.Size {
			return nil, fmt.Errorf("skill file %q is %d bytes; the manifest promised %d", paths[i], len(content), r.Size)
		}
		sum := sha256.Sum256(content)
		if "sha256:"+hex.EncodeToString(sum[:]) != r.Digest {
			return nil, fmt.Errorf("skill file %q does not match its manifest digest", paths[i])
		}
		contents[paths[i]] = content
	}
	s, err := fromFiles(contents)
	if err != nil {
		return nil, err
	}
	if !sameJSON(s.frontmatter, e.Frontmatter) {
		return nil, fmt.Errorf("skill at %q does not match its entry's frontmatter", e.URI)
	}
	return s, nil
}

// sameJSON compares two frontmatters as JSON values, so an integer parsed
// from YAML equals the float64 that encoding/json decodes from the wire.
func sameJSON(a, b map[string]any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	var va, vb any
	err := errors.Join(errA, errB, json.Unmarshal(ja, &va), json.Unmarshal(jb, &vb))
	return err == nil && reflect.DeepEqual(va, vb)
}

// validateEntry applies Python FastMCP's MCPSkill and SkillResource rules
// and returns each resource's path relative to the skill directory.
func validateEntry(e Entry) ([]string, error) {
	if err := validateFrontmatter(e.Frontmatter); err != nil {
		return nil, err
	}
	scheme, authority, segments, err := parseResourceURI(e.URI)
	if err != nil {
		return nil, err
	}
	if len(segments) == 0 || segments[len(segments)-1] != "SKILL.md" {
		return nil, errors.New("uri must identify a SKILL.md resource")
	}
	skillPath := segments[:len(segments)-1]
	uriName := unquote(authority)
	if len(skillPath) > 0 {
		uriName = skillPath[len(skillPath)-1]
	}
	if uriName != e.Frontmatter["name"] {
		return nil, errors.New("the final skill-path segment in uri must equal frontmatter.name")
	}
	uris := make([]string, 0, len(e.Resources))
	for _, r := range e.Resources {
		if !digestPattern.MatchString(r.Digest) || r.Size < 0 {
			return nil, fmt.Errorf("resource %q needs a sha256 digest and a non-negative size", r.URI)
		}
		uris = append(uris, r.URI)
	}
	if len(slices.Compact(slices.Sorted(slices.Values(uris)))) != len(uris) {
		return nil, errors.New("resources must contain each URI exactly once")
	}
	if !slices.Contains(uris, e.URI) {
		return nil, errors.New("resources must include the skill's SKILL.md URI")
	}
	paths := make([]string, 0, len(uris))
	for _, uri := range uris {
		file, err := fileWithin(uri, scheme, authority, skillPath)
		if err != nil {
			return nil, err
		}
		if slices.Contains(paths, file) {
			return nil, fmt.Errorf("duplicate skill file path: %q", file)
		}
		paths = append(paths, file)
	}
	return paths, nil
}

// fileWithin returns the path of uri relative to the skill directory, and
// fails when uri is outside it.
func fileWithin(uri, scheme, authority string, skillPath []string) (string, error) {
	rScheme, rAuthority, rSegments, err := parseResourceURI(uri)
	if err != nil {
		return "", err
	}
	if rScheme != scheme || rAuthority != authority || len(rSegments) <= len(skillPath) ||
		!slices.Equal(rSegments[:len(skillPath)], skillPath) {
		return "", errors.New("every resource URI must identify a file within the skill directory")
	}
	file := rSegments[len(skillPath):]
	if slices.ContainsFunc(file, func(s string) bool { return strings.ContainsAny(s, "/\\") }) {
		return "", errors.New("resource URI path contains an invalid segment")
	}
	return strings.Join(file, "/"), nil
}

var (
	schemePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	// urlsplit drops these characters anywhere in a URL.
	unsafeURLBytes = strings.NewReplacer("\t", "", "\r", "", "\n", "")
)

// parseResourceURI splits uri as Python's urllib.parse.urlsplit does and
// returns the lowercase scheme, the authority, and the decoded non-empty
// path segments.
func parseResourceURI(uri string) (scheme, authority string, segments []string, err error) {
	rest := unsafeURLBytes.Replace(strings.TrimLeft(uri, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\v\f\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f "))
	scheme = schemePattern.FindString(rest)
	if scheme == "" {
		return "", "", nil, errors.New("resource URI must include a scheme")
	}
	rest = rest[len(scheme):]
	rest, _, _ = strings.Cut(rest, "#")
	rest, _, _ = strings.Cut(rest, "?")
	if after, ok := strings.CutPrefix(rest, "//"); ok {
		authority, rest, _ = strings.Cut(after, "/")
	}
	for segment := range strings.SplitSeq(rest, "/") {
		decoded := unquote(segment)
		if decoded == "." || decoded == ".." {
			return "", "", nil, errors.New("resource URI path contains an invalid segment")
		}
		if decoded != "" {
			segments = append(segments, decoded)
		}
	}
	return strings.ToLower(strings.TrimSuffix(scheme, ":")), authority, segments, nil
}
