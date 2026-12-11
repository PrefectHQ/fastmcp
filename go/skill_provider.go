package fastmcp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// A SkillSource is a provider's skills, keyed by the slash-separated path
// each is served under, as in "ops/deploy" for the skill named deploy at
// skill://ops/deploy/. The last segment of a path is the skill's name, and
// no path lies inside another.
//
// The skills/list, skills/get, and resources/directory/read methods ask
// every provider added with [Server.AddSkillsProvider] on each request, so
// a source can serve different skills over time.
type SkillSource interface {
	Skills(ctx context.Context) (map[string]*skills.Skill, error)
}

// A SkillsProvider is a [Provider] that serves skills: its resources are
// the skills' files at skill:// URIs, and it is a [SkillSource] for the
// skills extension. [SkillCatalogProvider] is one.
type SkillsProvider interface {
	Provider
	SkillSource
}

// AddSkillsProvider adds p as [Server.AddProvider] does, and registers the
// skills extension, so that skills/list, skills/get, and
// resources/directory/read include the skills p serves. A provider added
// only with AddProvider serves its skill files as resources, but the
// extension's methods do not see its skills.
//
// Skills from the server's own [Server.AddSkill] come first, then each
// provider's in the order they were added, and the first skill at a path
// wins in the lists and in reads, so a skill's entry always describes the
// files a read returns.
//
// When a skill has files that only a later source serves at the same
// path, those files are neither listed nor readable. A later skill whose
// path lies inside an earlier skill's, or around it, is left out, with a
// warning, as [skills.Scan] leaves out a nested folder.
//
// Like AddSkill, AddSkillsProvider panics when it would register the
// extension after the server started serving, because that changes the
// capabilities, and when another extension has the skills identifier. A
// server that already has the extension, from AddSkill or an earlier
// AddSkillsProvider, takes a provider at any time, as [Server.AddProvider]
// does.
func (s *Server) AddSkillsProvider(p SkillsProvider) {
	s.mu.Lock()
	if msg := s.installSkillsExtension("AddSkillsProvider", true); msg != "" {
		s.mu.Unlock()
		panic(msg)
	}
	s.mu.Unlock()
	if b, ok := p.(interface{ bindServer(*Server, SkillsProvider) }); ok {
		b.bindServer(s, p)
	}
	s.AddProvider(p)
}

// skillCatalog returns every served skill by path that the request in ctx
// may read.
func (s *Server) skillCatalog(ctx context.Context) map[string]*skills.Skill {
	catalog, _ := s.claimedSkills(ctx)
	return s.readableSkills(ctx, catalog)
}

// claimedSkills returns every served skill by path: the server's own,
// then each source's, the first skill at a path winning. It also returns
// the owner of each path, which is the server for its own skills and the
// provider as it was added for the rest. A source that fails is logged and
// left out, as a provider whose list fails is.
func (s *Server) claimedSkills(ctx context.Context) (map[string]*skills.Skill, map[string]any) {
	return s.claimedSkillsWith(ctx, nil, nil)
}

// claimedSkillsWith is claimedSkills with the skills of the source known
// already, so that a provider that asks which of its skills it owns does
// not load them a second time, possibly differently.
func (s *Server) claimedSkillsWith(ctx context.Context, known SkillSource, knownSkills map[string]*skills.Skill) (map[string]*skills.Skill, map[string]any) {
	s.mu.Lock()
	catalog := make(map[string]*skills.Skill, len(s.skills))
	owners := make(map[string]any, len(s.skills))
	for name, skill := range s.skills {
		catalog[name] = skill
		owners[name] = s
	}
	s.mu.Unlock()
	for _, p := range s.currentProviders() {
		source, ok := p.(SkillSource)
		if !ok {
			continue
		}
		provided, err := knownSkills, error(nil)
		if source != known {
			provided, err = source.Skills(ctx)
		}
		if err != nil {
			s.logger().Warn("a skills provider failed, so its skills are left out", "provider", p, "error", err)
			continue
		}
		for path, skill := range provided {
			if _, taken := catalog[path]; taken {
				continue
			}
			// A skill inside another's path would have its files under the
			// other skill's URIs, where the other skill's files win.
			if other, nested := nestedIn(path, catalog); nested {
				s.logger().Warn("fastmcp: leaving out a skill that would nest in another", "skill", path, "other", other)
				continue
			}
			catalog[path] = skill
			owners[path] = p
		}
	}
	return catalog, owners
}

// nestedIn returns a path of catalog that path lies inside or that lies
// inside path, and whether there is one.
func nestedIn(path string, catalog map[string]*skills.Skill) (string, bool) {
	for other := range catalog {
		if strings.HasPrefix(path, other+"/") || strings.HasPrefix(other, path+"/") {
			return other, true
		}
	}
	return "", false
}

// A SkillLoader returns the skills a [SkillCatalogProvider] serves now,
// keyed as a [SkillSource] keys them. It runs on every request that needs
// the skills, so it may return different skills over time.
type SkillLoader func(ctx context.Context) (map[string]*skills.Skill, error)

// SkillCatalogProvider serves the skills its [SkillLoader] returns:
// every file at skill://<path>/<file>, and a _manifest at
// skill://<path>/_manifest that lists the files as Python FastMCP's client
// reads them. Add it with [Server.AddSkillsProvider].
//
// The loader's result is checked with [skills.ValidateCatalog] on every
// use; an invalid one fails the request that needed it.
type SkillCatalogProvider struct {
	BaseProvider
	load SkillLoader

	// bound is the server the provider was added to with AddSkillsProvider,
	// which it asks which paths it owns and which logger to use.
	bound atomic.Pointer[boundServer]
}

// boundServer is a server and the provider as it was added to it, which is
// the value the server records as the owner of the provider's paths.
type boundServer struct {
	server *Server
	owner  SkillsProvider
}

func (p *SkillCatalogProvider) bindServer(s *Server, owner SkillsProvider) {
	p.bound.Store(&boundServer{s, owner})
}

// logger returns the logger of the server the provider was added to, or
// the default logger.
func (p *SkillCatalogProvider) logger() *slog.Logger {
	if b := p.bound.Load(); b != nil {
		return b.server.logger()
	}
	return slog.Default()
}

// owns returns the paths of catalog, the skills this provider loaded, that
// it serves, which are all of them until the provider is added to a
// server, and then those that no earlier source serves.
func (p *SkillCatalogProvider) owns(ctx context.Context, catalog map[string]*skills.Skill) func(path string) bool {
	b := p.bound.Load()
	if b == nil {
		return func(string) bool { return true }
	}
	_, owners := b.server.claimedSkillsWith(ctx, b.owner, catalog)
	return func(path string) bool { return owners[path] == any(b.owner) }
}

// NewSkillCatalogProvider returns a provider that serves what load
// returns.
func NewSkillCatalogProvider(load SkillLoader) *SkillCatalogProvider {
	return &SkillCatalogProvider{load: load}
}

// Skills returns the skills the loader returns, after checking their
// paths. A loader that panics fails with an error that holds the panic
// value, so the server leaves this provider's skills out and keeps serving
// the rest.
func (p *SkillCatalogProvider) Skills(ctx context.Context) (map[string]*skills.Skill, error) {
	catalog, err := p.loadRecovered(ctx)
	if err != nil {
		return nil, err
	}
	if err := skills.ValidateCatalog(catalog); err != nil {
		return nil, err
	}
	return catalog, nil
}

// loadRecovered runs the loader, and returns a panic in it as an error.
func (p *SkillCatalogProvider) loadRecovered(ctx context.Context) (catalog map[string]*skills.Skill, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("fastmcp: the skill loader panicked: %v", v)
		}
	}()
	return p.load(ctx)
}

// ListResources returns a resource for each file of each skill and for
// each skill's _manifest, except for skills that an earlier source serves
// at the same path.
func (p *SkillCatalogProvider) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	catalog, err := p.Skills(ctx)
	if err != nil {
		return nil, err
	}
	owns := p.owns(ctx, catalog)
	var resources []*mcp.Resource
	for path, skill := range catalog {
		if !owns(path) {
			continue
		}
		for file := range skill.Files() {
			resources = append(resources, skillFileResource(path, skill, file))
		}
		resources = append(resources, skillManifestResource(path, skill))
	}
	return resources, nil
}

// ReadResource reads a file of a skill, or its _manifest. It reports false
// for a URI that is not in a skill this provider serves. A URI below the
// path of a skill it serves is answered here, with a not-found error when
// the skill has no such file or an earlier source serves the path, so a
// later source's file never appears under another skill's path. When the
// loader fails, the read fails with that error, which is logged.
func (p *SkillCatalogProvider) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	uri := req.Params.URI
	if !strings.HasPrefix(uri, "skill://") {
		return nil, false, nil
	}
	catalog, err := p.Skills(ctx)
	if err != nil {
		p.logger().Error("a skills provider failed to read a skill file", "uri", uri, "error", err)
		return nil, true, err
	}
	path, skill, file, ok := skills.Locate(catalog, uri)
	if !ok {
		return nil, false, nil
	}
	if !p.owns(ctx, catalog)(path) {
		return nil, true, mcp.ResourceNotFoundError(uri)
	}
	var r *mcp.Resource
	var content []byte
	var text bool
	if file == skills.ManifestFile {
		r, content, text = skillManifestResource(path, skill), skill.Manifest(), true
	} else if content, ok = skill.File(file); ok {
		r = skillFileResource(path, skill, file)
		text = strings.HasPrefix(r.MIMEType, "text/") && utf8.Valid(content)
	} else {
		return nil, true, mcp.ResourceNotFoundError(uri)
	}
	res, err := fixedContents(r, content, text)(ctx, req)
	return res, true, err
}
