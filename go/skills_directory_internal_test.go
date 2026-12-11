package fastmcp

import (
	"log/slog"
	"sync"
	"testing"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// catalogOf returns a catalog with one skill, named name.
func catalogOf(t *testing.T, name string) map[string]*skills.Skill {
	t.Helper()
	s, err := skills.New(name, "The "+name+" skill.", "# "+name+"\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]*skills.Skill{name: s}
}

func TestAReloadThatStartsLaterIsTheOneServed(t *testing.T) {
	t.Parallel()
	older, newer := catalogOf(t, "older"), catalogOf(t, "newer")
	firstScanning, releaseFirst := make(chan struct{}), make(chan struct{})
	var scans int
	p := &SkillsDirectoryProvider{}
	p.SkillCatalogProvider = NewSkillCatalogProvider(p.load)
	p.scan = func(*slog.Logger, ...string) (map[string]*skills.Skill, error) {
		scans++
		if scans == 1 {
			close(firstScanning)
			<-releaseFirst
			return older, nil
		}
		return newer, nil
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = p.Reload() })
	<-firstScanning
	wg.Go(func() { _ = p.Reload() })

	close(releaseFirst)
	wg.Wait()

	if _, ok := p.current["newer"]; !ok {
		t.Fatalf("serving %v", p.current)
	}
}
