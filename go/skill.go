package fastmcp

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// AddSkill serves skill under the io.modelcontextprotocol/skills extension,
// at skill://<name>/. Each of its files is a resource at the URI
// [skills.FileURI] gives, a skill://<name>/_manifest resource lists the
// files as Python FastMCP's client reads them, and the skills/list and
// skills/get methods describe the skill with each file's size and SHA-256
// digest.
//
// A skill added under a name that is already served replaces the earlier
// one, and the server logs a warning, unless [WithOnDuplicate] says
// otherwise. A file whose URI another resource already has follows the
// same rule; with [DuplicateIgnore] the other resource keeps the URI.
//
// AddSkill panics once the server has started serving, which is after the
// first call of Handler, Run, InMemory, or MCP, because the first skill
// registers the skills extension, and the SDK reads the capabilities that
// changes without a lock. It also panics when an extension from
// [WithExtension] has the skills extension's identifier.
func (s *Server) AddSkill(skill *skills.Skill) {
	name := skill.Name()
	// Held until the component is registered, so that two adds of one key
	// cannot both pass admit.
	s.adding.Lock()
	defer s.adding.Unlock()
	if !s.admit("skill", name) {
		return
	}
	s.mu.Lock()
	old := s.skills[name]
	s.mu.Unlock()
	// Every file is admitted before anything changes, so a refused
	// duplicate leaves the server as it was. A file of the skill being
	// replaced is not a duplicate.
	var replaced []string
	if old != nil {
		replaced = resourceURIs(old)
	}
	skipped := map[string]bool{}
	for _, uri := range resourceURIs(skill) {
		if !slices.Contains(replaced, uri) && !s.admit("resource", uri) {
			skipped[uri] = true
		}
	}

	s.mu.Lock()
	if msg := s.installSkillsExtension("AddSkill", false); msg != "" {
		s.mu.Unlock()
		panic(msg)
	}
	s.skills[name] = skill
	s.mu.Unlock()

	s.register("skill", name)
	defer s.changed("skill")
	// A skill's files have no checks of their own, so a resource it
	// replaces at the same URI takes its checks with it.
	defer s.forgetComponentAuth("resource", resourceURIs(skill)...)
	// The replacement may have fewer files, and a file it drops must not
	// stay readable.
	if old != nil {
		s.unregister("resource", replaced...)
		s.mcp.RemoveResources(replaced...)
	}

	for file, content := range skill.Files() {
		r := skillFileResource(name, skill, file)
		if skipped[r.URI] {
			continue
		}
		text := strings.HasPrefix(r.MIMEType, "text/") && utf8.Valid(content)
		s.register("resource", r.URI)
		s.mcp.AddResource(r, fixedContents(r, content, text))
	}
	manifest := skillManifestResource(name, skill)
	if !skipped[manifest.URI] {
		s.register("resource", manifest.URI)
		s.mcp.AddResource(manifest, fixedContents(manifest, skill.Manifest(), true))
	}
}

// installSkillsExtension registers the skills extension for the method
// named caller unless it is registered, and returns the message to panic
// with when it cannot: the server is serving, or another extension has the
// identifier. The caller holds s.mu, which markServing also takes, so
// serving cannot start between the check and the change to the
// capabilities.
//
// With joinExisting, a server that is serving and already has the
// extension is not an error, because adding a source then changes no
// capability.
func (s *Server) installSkillsExtension(caller string, joinExisting bool) string {
	registered := s.extension(skills.ExtensionID)
	_, ours := registered.(skillsExtension)
	if ours && joinExisting {
		return ""
	}
	if s.serving.Load() {
		return "fastmcp: " + caller + " after the server started serving"
	}
	if registered != nil && !ours {
		return fmt.Sprintf("fastmcp: %s cannot serve skills, because another extension, %T, has the identifier %q",
			caller, registered, skills.ExtensionID)
	}
	if registered == nil {
		ext := skillsExtension{server: s}
		s.installExtension(registeredExtension{ext.Identifier(), ext}, ext.Methods(), ext.Settings())
	}
	return ""
}

// skillsExtension is the io.modelcontextprotocol/skills extension: the
// capability, and the skills/list and skills/get methods. AddSkill
// registers it with the first skill.
type skillsExtension struct {
	BaseExtension
	server *Server
}

func (skillsExtension) Identifier() string { return skills.ExtensionID }

// Settings declares directoryRead, because the extension serves
// resources/directory/read for every directory in the skill namespaces.
func (skillsExtension) Settings() map[string]any { return map[string]any{"directoryRead": true} }

func (e skillsExtension) Methods() []Method {
	return []Method{
		CustomMethod("skills/list", e.server.listSkills),
		CustomMethod("skills/get", e.server.getSkill),
		CustomMethod("resources/directory/read", e.server.readDirectory),
	}
}

// resourceURIs returns the URI of every resource AddSkill registers for
// skill.
func resourceURIs(skill *skills.Skill) []string {
	uris := []string{skills.FileURI(skill.Name(), skills.ManifestFile)}
	for file := range skill.Files() {
		uris = append(uris, skills.FileURI(skill.Name(), file))
	}
	return uris
}

// skillFileResource describes the file of skill served at skillPath.
func skillFileResource(skillPath string, skill *skills.Skill, file string) *mcp.Resource {
	r := &mcp.Resource{
		URI:      skills.FileURI(skillPath, file),
		Name:     skillPath + "/" + file,
		MIMEType: skills.FileMIMEType(file),
	}
	if file == "SKILL.md" {
		r.Description, _ = skill.Entry().Frontmatter["description"].(string)
	}
	return r
}

// skillManifestResource describes the _manifest of skill served at
// skillPath.
func skillManifestResource(skillPath string, skill *skills.Skill) *mcp.Resource {
	return &mcp.Resource{
		URI:         skills.FileURI(skillPath, skills.ManifestFile),
		Name:        skillPath + "/" + skills.ManifestFile,
		Description: "File listing for " + skill.Name(),
		MIMEType:    "application/json",
	}
}

// fixedContents returns a handler that reads content as r, sent as text or
// as a blob. Python FastMCP sends a skill file as text when its MIME type
// is text/* and it is valid UTF-8, and the _manifest always as text.
func fixedContents(r *mcp.Resource, content []byte, text bool) mcp.ResourceHandler {
	c := &mcp.ResourceContents{URI: r.URI, MIMEType: r.MIMEType, Blob: content}
	if text {
		c = &mcp.ResourceContents{URI: r.URI, MIMEType: r.MIMEType, Text: string(content)}
	}
	return func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{c}}, nil
	}
}

// listSkills answers skills/list with one page of the served skills, in
// URI order, at most the server's page size, paged by URI as the
// dispatcher pages the component lists.
func (s *Server) listSkills(ctx context.Context, params *skills.ListParams) (*skills.ListResult, error) {
	catalog := s.skillCatalog(ctx)
	entries := make([]skills.Entry, 0, len(catalog))
	for path, skill := range catalog {
		entries = append(entries, skill.EntryAt(path))
	}
	slices.SortFunc(entries, func(a, b skills.Entry) int { return cmp.Compare(a.URI, b.URI) })

	page, next, err := pageOf(entries, func(e skills.Entry) string { return e.URI }, params.Cursor, s.pageSize())
	if err != nil {
		return nil, err
	}
	return &skills.ListResult{Cacheable: s.cacheable(), Skills: page, NextCursor: next}, nil
}

// getSkill answers skills/get with the skill whose SKILL.md is at the
// requested URI.
func (s *Server) getSkill(ctx context.Context, params *skills.GetParams) (*skills.GetResult, error) {
	for path, skill := range s.skillCatalog(ctx) {
		if entry := skill.EntryAt(path); entry.URI == params.URI {
			return &skills.GetResult{Cacheable: s.cacheable(), Skill: entry}, nil
		}
	}
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown skill URI: " + params.URI}
}

// cacheable returns the cache fields of a skills result. The SDK fills
// them for its own methods only, so this applies [WithCache] and the
// protocol's default scope the same way.
func (s *Server) cacheable() mcp.Cacheable { return s.resolveCacheable(mcp.Cacheable{}) }

// resolveCacheable returns the cache fields the SDK would send in place of
// c: those of [WithCache] when it was given, and the protocol's default
// scope when none is set.
func (s *Server) resolveCacheable(c mcp.Cacheable) mcp.Cacheable {
	if s.cfg.cache != nil && c.CacheScope == "" && c.TTLMs == 0 {
		c = *s.cfg.cache
	}
	c.CacheScope = cmp.Or(c.CacheScope, "public")
	return c
}
