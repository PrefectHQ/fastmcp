package fastmcp

import (
	"errors"
	"os/user"
	"testing"
)

var errNoHome = errors.New("$HOME is not defined")

func TestHomeDirFallsBackToTheUserDatabase(t *testing.T) {
	t.Parallel()
	fromEnv := func() (string, error) { return "", errNoHome }
	cases := map[string]struct {
		fromEnv func() (string, error)
		current func() (*user.User, error)
		want    string
		wantErr error
	}{
		"environment":         {func() (string, error) { return "/env", nil }, nil, "/env", nil},
		"database":            {fromEnv, func() (*user.User, error) { return &user.User{HomeDir: "/db"}, nil }, "/db", nil},
		"no database":         {fromEnv, func() (*user.User, error) { return nil, errors.New("no passwd") }, "", errNoHome},
		"no home in database": {fromEnv, func() (*user.User, error) { return &user.User{}, nil }, "", errNoHome},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := homeDir(tc.fromEnv, tc.current)
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

// It replaces a package variable, so it cannot run in parallel.
func TestProvidersNeedAHomeDirectory(t *testing.T) { //nolint:paralleltest // see above
	old := userHomeDir
	userHomeDir = func() (string, error) { return "", errNoHome }
	t.Cleanup(func() { userHomeDir = old })

	_, vendorErr := ClaudeSkillsProvider()
	_, tildeErr := NewSkillsDirectoryProvider([]string{"~/skills"})

	if !errors.Is(vendorErr, errNoHome) || !errors.Is(tildeErr, errNoHome) {
		t.Fatalf("vendor %v, tilde %v", vendorErr, tildeErr)
	}
}
