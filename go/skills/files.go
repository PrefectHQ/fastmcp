package skills

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// The limits Python and TypeScript FastMCP apply to one skill.
const (
	maxFiles = 512
	maxBytes = 16 * 1024 * 1024
)

func validateLimits(files, bytes int64) error {
	if files > maxFiles {
		return fmt.Errorf("a skill may contain at most %d files", maxFiles)
	}
	if bytes > maxBytes {
		return fmt.Errorf("a skill may contain at most %d bytes", maxBytes)
	}
	return nil
}

// validateRelativePath accepts the paths Python's _validate_relative_path
// accepts, and also requires UTF-8, which Python's str guarantees.
func validateRelativePath(path string) error {
	if path == "" {
		return errors.New("skill file paths must be non-empty strings")
	}
	if strings.HasPrefix(path, "/") || hasWindowsDrive(path) || strings.ContainsAny(path, "\\\x00") || !utf8.ValidString(path) {
		return fmt.Errorf("skill file path must be relative POSIX: %q", path)
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("skill file path contains an invalid segment: %q", path)
		}
	}
	return nil
}

// hasWindowsDrive reports whether Python's PureWindowsPath would see a drive
// such as "C:", which is any character followed by a colon.
func hasWindowsDrive(path string) bool {
	_, size := utf8.DecodeRuneInString(path)
	return strings.HasPrefix(path[size:], ":")
}

// validateFiles applies Python's _validate_files to a skill's contents and
// returns the paths in sorted order.
func validateFiles(files map[string][]byte) ([]string, error) {
	paths := slices.Sorted(maps.Keys(files))
	var total int64
	for _, path := range paths {
		if err := validateRelativePath(path); err != nil {
			return nil, err
		}
		total += int64(len(files[path]))
	}
	if _, ok := files["SKILL.md"]; !ok {
		return nil, errors.New("a skill must contain SKILL.md")
	}
	// Servers answer a skill's _manifest URI with the manifest they build,
	// so a file of that name could be listed but never read.
	if _, ok := files[ManifestFile]; ok {
		return nil, errors.New("a skill file cannot be named " + ManifestFile + ", which is the name of the skill's manifest")
	}
	if err := validateLimits(int64(len(files)), total); err != nil {
		return nil, err
	}
	for _, path := range paths {
		parts := strings.Split(path, "/")
		for i := 1; i < len(parts); i++ {
			if _, ok := files[strings.Join(parts[:i], "/")]; ok {
				return nil, fmt.Errorf("skill file is also used as a directory: %q", path)
			}
		}
	}
	return paths, nil
}
