package fastmcp

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// SkillsDirectoryProvider serves every skill folder below one or more
// root directories, read by [skills.Scan]: a folder that holds a SKILL.md
// is a skill, served at its path relative to its root, so
// root/ops/deploy/SKILL.md is at skill://ops/deploy/SKILL.md. Add it with
// [Server.AddSkillsProvider].
//
// The folders are read when the provider is built, and an invalid folder
// is an error then, so a server never starts with skills missing. With
// [SkillsReloadOnRequest] the folders are read again on each request, to
// follow edits as you make them; when a read finds an invalid folder, the
// provider logs the error and keeps serving the last valid skills.
// [SkillsDirectoryProvider.Reload] reads them again on demand.
type SkillsDirectoryProvider struct {
	*SkillCatalogProvider
	roots    []string
	onDemand bool
	// scan reads the roots; it is skills.ScanLogged outside tests.
	scan func(logger *slog.Logger, roots ...string) (map[string]*skills.Skill, error)

	// reloading is held from a reload's scan to its store, so that a reload
	// that started earlier cannot store its older skills over a later one's.
	reloading sync.Mutex
	// requested shares one reload among the requests that need the skills
	// at once, with SkillsReloadOnRequest.
	requested singleflight.Group

	mu      sync.Mutex
	current map[string]*skills.Skill
}

// A SkillsDirectoryOption changes how a [SkillsDirectoryProvider] reads its
// folders.
type SkillsDirectoryOption func(*SkillsDirectoryProvider)

// SkillsReloadOnRequest makes the provider read its folders again on every
// request that needs the skills, instead of once.
func SkillsReloadOnRequest() SkillsDirectoryOption {
	return func(p *SkillsDirectoryProvider) { p.onDemand = true }
}

// NewSkillsDirectoryProvider reads the skills below roots and returns a
// provider that serves them. A leading "~" in a root is the user's home
// directory. When a path is below more than one root, the first root
// wins. A root that does not exist holds no skills. It fails when a folder
// is not a valid skill; [skills.Scan] describes the error.
func NewSkillsDirectoryProvider(roots []string, opts ...SkillsDirectoryOption) (*SkillsDirectoryProvider, error) {
	p := &SkillsDirectoryProvider{scan: skills.ScanLogged}
	p.SkillCatalogProvider = NewSkillCatalogProvider(p.load)
	for _, root := range roots {
		expanded, err := expandHome(root)
		if err != nil {
			return nil, err
		}
		p.roots = append(p.roots, expanded)
	}
	for _, opt := range opts {
		opt(p)
	}
	// The directory is read even when it is read again per request, so an
	// invalid folder fails at startup.
	if err := p.Reload(); err != nil {
		return nil, err
	}
	return p, nil
}

// Reload reads the folders again. When a folder is invalid it returns the
// error and keeps the skills read before. Reloads run one at a time, so
// the skills served are those of the reload that started last. When the skills changed, the
// server the provider was added to tells clients listening for resource
// list changes, as [Server.NotifyResourcesChanged] does.
func (p *SkillsDirectoryProvider) Reload() error {
	p.reloading.Lock()
	defer p.reloading.Unlock()
	found, err := p.scan(p.logger(), p.roots...)
	if err != nil {
		return err
	}
	p.mu.Lock()
	changed := !sameCatalog(p.current, found)
	p.current = found
	p.mu.Unlock()
	// Clients that listen for resource list changes re-read the skills;
	// without this, an edit on disk would reach only clients that list
	// again on their own.
	if b := p.bound.Load(); changed && b != nil {
		b.server.NotifyResourcesChanged()
	}
	return nil
}

// sameCatalog reports whether two catalogs serve the same skills with the
// same files, by their manifests, which hold each file's digest.
func sameCatalog(a, b map[string]*skills.Skill) bool {
	return maps.EqualFunc(a, b, func(x, y *skills.Skill) bool { return bytes.Equal(x.Manifest(), y.Manifest()) })
}

func (p *SkillsDirectoryProvider) load(context.Context) (map[string]*skills.Skill, error) {
	if p.onDemand {
		// Requests that arrive while a reload runs share it, so a burst of
		// reads scans the folders once, not once each.
		_, err, _ := p.requested.Do("reload", func() (any, error) { return nil, p.Reload() })
		if err != nil {
			p.logger().Error("keeping the last valid skills", "error", err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current, nil
}

// expandHome replaces a leading "~" in path with the user's home
// directory, and makes the result absolute.
func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := userHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[1:])
	}
	return filepath.Abs(path)
}

// homeDir returns the user's home directory from the environment, or when
// that has none, from the user database, as Python's Path.home() does, so
// a server started without HOME, such as a systemd unit, still finds it.
func homeDir(fromEnv func() (string, error), current func() (*user.User, error)) (string, error) {
	home, err := fromEnv()
	if err == nil {
		return home, nil
	}
	u, userErr := current()
	if userErr != nil || u.HomeDir == "" {
		return "", err
	}
	return u.HomeDir, nil
}

// userHomeDir is a variable so that a test can make it fail.
var userHomeDir = func() (string, error) { return homeDir(os.UserHomeDir, user.Current) }
