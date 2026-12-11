package fastmcp

import (
	"slices"
	"testing"
)

func TestAProgramInheritsOnlyTheVariablesPythonPasses(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"linux":   {"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER"},
		"windows": {"APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATH", "PATHEXT", "PROCESSOR_ARCHITECTURE", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE"},
	}
	for goos, want := range cases {
		if got := inheritedEnv(goos); !slices.Equal(got, want) {
			t.Errorf("%s: got %v", goos, got)
		}
	}
}

func TestAProgramDoesNotInheritAShellFunction(t *testing.T) {
	t.Parallel()
	env := map[string]string{"PATH": "() { evil; }", "HOME": "/home/me", "APPDATA": "/home/me", "SECRET": "s3cret"}
	lookup := func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
	got := defaultCommandEnv(lookup)
	if !slices.Equal(got, []string{"HOME=/home/me"}) && !slices.Equal(got, []string{"APPDATA=/home/me"}) {
		t.Fatalf("got %v", got)
	}
}

func TestAKillAskedForBeforeTheProgramStartsKillsItOnceItDoes(t *testing.T) {
	t.Parallel()
	b := &backendSession{}
	b.terminate()
	killed := false
	b.onKill(func() { killed = true })
	if !killed {
		t.Fatal("not killed")
	}
}
