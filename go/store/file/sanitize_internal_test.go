package file

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

// pythonNames is testdata/python-names.json, which
// interop/testdata/store_python.py writes with py-key-value's own
// sanitization strategies.
type pythonNames struct {
	Sanitized         map[string]map[string]string `json:"sanitized"`
	LinuxKeyMaxLength []struct {
		DirectoryLength int `json:"directory_length"`
		MaxLength       int `json:"max_length"`
	} `json:"linux_key_max_length"`
	CollectionMaxLength int `json:"collection_max_length"`
}

func readPythonNames(t *testing.T) pythonNames {
	t.Helper()
	data, err := os.ReadFile("testdata/python-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var names pythonNames
	if err := json.Unmarshal(data, &names); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestSanitizeMatchesPython(t *testing.T) {
	t.Parallel()
	for length, names := range readPythonNames(t).Sanitized {
		maxLength, err := strconv.Atoi(length)
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range names {
			if got := sanitize(name, maxLength); got != want {
				t.Errorf("sanitize(%q, %d) = %q, want %q", name, maxLength, got, want)
			}
		}
	}
}

func TestMaxKeyLengthMatchesPythonOnLinux(t *testing.T) {
	t.Parallel()
	names := readPythonNames(t)
	for _, c := range names.LinuxKeyMaxLength {
		if got := maxKeyLength(strings.Repeat("d", c.DirectoryLength), "linux"); got != c.MaxLength {
			t.Errorf("for a directory of %d characters got %d, want %d", c.DirectoryLength, got, c.MaxLength)
		}
	}
	if maxCollectionLength != names.CollectionMaxLength {
		t.Errorf("maxCollectionLength = %d, Python's is %d", maxCollectionLength, names.CollectionMaxLength)
	}
}

func TestMaxKeyLengthUsesEachSystemsPathLimit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		dir  string
		goos string
		want int
	}{
		{`C:\Users\me\AppData\fastmcp`, "windows", 260 - 27},
		{"/Users/me/" + strings.Repeat("d", 900), "darwin", 1024 - 910},
		{"/var/lib/fastmcp", "freebsd", 250},
		{"/" + strings.Repeat("d", 4090), "linux", minKeyLength},
	}
	for _, c := range cases {
		if got := maxKeyLength(c.dir, c.goos); got != c.want {
			t.Errorf("maxKeyLength(%d characters, %s) = %d, want %d", len(c.dir), c.goos, got, c.want)
		}
	}
}

// TestMaxKeyLengthMeasuresTheDirectoryAsPythonWritesIt uses a directory
// long enough that the path limit binds. Python measures
// Path(directory).as_posix(), which drops a trailing slash, a leading "./",
// and doubled slashes.
func TestMaxKeyLengthMeasuresTheDirectoryAsPythonWritesIt(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat("d", 3995)
	cases := []struct {
		dir  string
		want int
	}{
		{"/tmp/" + deep, 4096 - 4000},
		{"/tmp/" + deep + "/", 4096 - 4000},
		{"/tmp//" + deep, 4096 - 4000},
		{"/tmp/./" + deep, 4096 - 4000},
		{"./" + deep, 4096 - 3995},
		{deep, 4096 - 3995},
	}
	for _, c := range cases {
		if got := maxKeyLength(c.dir, "linux"); got != c.want {
			t.Errorf("maxKeyLength(%q...) = %d, want %d", c.dir[:7], got, c.want)
		}
	}
}
