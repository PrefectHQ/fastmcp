package file

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// These limits are what Python's os.pathconf reports for PC_NAME_MAX and
// PC_PATH_MAX, which FileTreeV1KeySanitizationStrategy and
// FileTreeV1CollectionSanitizationStrategy read to size names.
const (
	nameMax      = 255
	pathMaxOther = 4096
)

var pathMax = map[string]int{"windows": 260, "darwin": 1024}

// maxKeyLength is the longest file name stem, before ".json", that
// FileTreeV1KeySanitizationStrategy allows for keys in a store rooted at
// dir on the operating system goos. Python measures the directory as
// pathlib writes it, without a trailing slash, "." components, or doubled
// slashes, which filepath.Clean also removes. The two differ for a path
// that starts with exactly two slashes, which pathlib keeps, and for ".."
// components, which pathlib keeps and Clean resolves.
func maxKeyLength(dir, goos string) int {
	limit, ok := pathMax[goos]
	if !ok {
		limit = pathMaxOther
	}
	// A deep directory on Windows can leave too little room for any key;
	// the floor keeps sanitize's arithmetic in range, and writing such a
	// file then fails with the operating system's error.
	return max(min(limit-utf8.RuneCountInString(filepath.Clean(dir)), nameMax-len(".json")), minKeyLength)
}

// minKeyLength is the shortest limit maxKeyLength returns: room for "S_",
// a hyphen, the 8-digit hash, and a few characters of the name.
const minKeyLength = 16

// maxCollectionLength leaves room for the "-info.json" suffix of the
// collection's metadata file, as FileTreeV1CollectionSanitizationStrategy
// does.
const maxCollectionLength = nameMax - len("-info.json")

// sanitize turns a key or collection name into a file name stem the way
// py-key-value's HybridSanitizationStrategy does with FileTreeV1's
// settings, so that this store and Python's find the same files. A name of
// letters, digits, and underscores up to maxLength stays as it is. Any
// other name has each run of other characters replaced by one underscore,
// an "S_" prefix, and, when a character was replaced, the first 8 hex
// digits of the name's SHA-256 after a hyphen, so that names that differ
// only in those characters still get different files.
func sanitize(name string, maxLength int) string {
	var b strings.Builder
	replaced := false
	for _, r := range name {
		switch {
		case isAlphanumeric(r) || r == '_':
			b.WriteRune(r)
			replaced = false
		case !replaced:
			b.WriteByte('_')
			replaced = true
		}
	}
	clean := b.String()
	if clean == "_" && replaced {
		clean = ""
	}
	if clean != name {
		sum := sha256.Sum256([]byte(name))
		const overhead = len("S_") + len("-") + 8
		return "S_" + clean[:min(len(clean), maxLength-overhead)] + "-" + hex.EncodeToString(sum[:])[:8]
	}
	if len(clean) > maxLength {
		return "S_" + clean[:maxLength-len("S_")]
	}
	return clean
}

func isAlphanumeric(c rune) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}
