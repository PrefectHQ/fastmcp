package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

var frontmatterPattern = regexp.MustCompile(`(?s)\A---\r?\n(.*?)\r?\n---(?:\r?\n|\z)`)

func jsonNumber(s string) json.Number { return json.Number(s) }

// parseFrontmatter reads the YAML frontmatter of a SKILL.md as Python
// FastMCP's parse_frontmatter does: UTF-8 with an optional byte-order mark,
// LF or CRLF line endings, and only JSON values.
func parseFrontmatter(content []byte) (map[string]any, error) {
	if !utf8.Valid(content) {
		return nil, errors.New("SKILL.md is not valid UTF-8")
	}
	match := frontmatterPattern.FindSubmatch(bytes.TrimPrefix(content, byteOrderMark))
	if match == nil {
		return nil, errors.New("SKILL.md must begin with YAML frontmatter")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(match[1], &doc); err != nil {
		return nil, fmt.Errorf("frontmatter is not valid YAML: %w", err)
	}
	value, err := convertNode(&doc)
	if err != nil {
		return nil, err
	}
	frontmatter, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("frontmatter must be a mapping")
	}
	return frontmatter, validateFrontmatter(frontmatter)
}

var byteOrderMark = []byte{0xef, 0xbb, 0xbf}

// validateFrontmatter applies the Agent Skills field rules from Python
// FastMCP's SkillFrontmatter.
func validateFrontmatter(fm map[string]any) error {
	name, _ := fm["name"].(string)
	if !validName(name) {
		return errors.New("name must be 1-64 lowercase letters, digits, or hyphens; " +
			"it cannot start or end with a hyphen or contain consecutive hyphens")
	}
	description, ok := fm["description"].(string)
	if !ok || strings.TrimFunc(description, isPythonSpace) == "" || utf8.RuneCountInString(description) > 1024 {
		return errors.New("description must contain 1-1024 characters")
	}
	if value, ok := fm["license"]; ok && !isString(value) {
		return errors.New("license must be a string")
	}
	if value, ok := fm["allowed-tools"]; ok && !isString(value) && !isStringList(value) {
		return errors.New("allowed-tools must be a string or a list of strings")
	}
	if value, ok := fm["compatibility"]; ok {
		compatibility, isStr := value.(string)
		if !isStr {
			return errors.New("compatibility must be a string")
		}
		if n := utf8.RuneCountInString(compatibility); n < 1 || n > 500 {
			return errors.New("compatibility must contain 1-500 characters")
		}
	}
	if value, ok := fm["metadata"]; ok {
		if _, isMap := value.(map[string]any); !isMap {
			return errors.New("metadata must be a mapping")
		}
	}
	return nil
}

// validName matches Python's ^(?!-)(?!.*--)[a-z0-9-]+(?<!-)$ with at most
// 64 characters. Go's regexp has no lookaround, so the rule is spelled out.
func validName(name string) bool {
	return name != "" && len(name) <= 64 &&
		strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" &&
		!strings.HasPrefix(name, "-") && !strings.HasSuffix(name, "-") &&
		!strings.Contains(name, "--")
}

// isPythonSpace matches Python's str.isspace, which also counts the
// information separators U+001C to U+001F as whitespace.
func isPythonSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func isStringList(value any) bool {
	list, ok := value.([]any)
	for _, item := range list {
		ok = ok && isString(item)
	}
	return ok
}

// copyMap deep-copies a frontmatter value so callers cannot change a Skill.
func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = copyValue(v)
	}
	return out
}

func copyValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return copyMap(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = copyValue(item)
		}
		return out
	}
	return value
}
