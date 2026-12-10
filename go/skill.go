package fastmcp

import (
	"cmp"
	"context"
	"fmt"
	"mime"
	"path"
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
// one, and the server logs a warning.
//
// AddSkill panics once the server has started serving, which is after the
// first call of Handler, Run, InMemory, or MCP, because the first skill
// registers the skills extension, and the SDK reads the capabilities that
// changes without a lock. It also panics when an extension from
// [WithExtension] has the skills extension's identifier.
func (s *Server) AddSkill(skill *skills.Skill) {
	name := skill.Name()
	ext := skillsExtension{server: s}
	methods := ext.Methods()
	// The check and the change to the capabilities happen under one lock,
	// which markServing also takes, so serving cannot start between them.
	s.mu.Lock()
	if s.serving.Load() {
		s.mu.Unlock()
		panic("fastmcp: AddSkill after the server started serving")
	}
	registered := s.extension(skills.ExtensionID)
	if _, ours := registered.(skillsExtension); registered != nil && !ours {
		s.mu.Unlock()
		panic(fmt.Sprintf("fastmcp: AddSkill cannot serve skills, because another extension, %T, has the identifier %q",
			registered, skills.ExtensionID))
	}
	if registered == nil {
		s.installExtension(registeredExtension{ext.Identifier(), ext}, methods, nil)
	}
	old := s.skills[name]
	s.skills[name] = skill
	s.mu.Unlock()

	s.register("skill", name)
	defer s.changed("skill")
	// The replacement may have fewer files, and a file it drops must not
	// stay readable. Its own files are not duplicates of the old ones.
	if old != nil {
		uris := resourceURIs(old)
		s.unregister("resource", uris...)
		s.mcp.RemoveResources(uris...)
	}

	description, _ := skill.Entry().Frontmatter["description"].(string)
	for file, content := range skill.Files() {
		r := &mcp.Resource{
			URI:      skills.FileURI(name, file),
			Name:     name + "/" + file,
			MIMEType: skillFileMIMEType(file),
		}
		if file == "SKILL.md" {
			r.Description = description
		}
		text := strings.HasPrefix(r.MIMEType, "text/") && utf8.Valid(content)
		s.register("resource", r.URI)
		s.mcp.AddResource(r, fixedContents(r, content, text))
	}
	manifest := &mcp.Resource{
		URI:         skills.FileURI(name, "_manifest"),
		Name:        name + "/_manifest",
		Description: "File listing for " + name,
		MIMEType:    "application/json",
	}
	s.register("resource", manifest.URI)
	s.mcp.AddResource(manifest, fixedContents(manifest, skill.Manifest(), true))
}

// skillsExtension is the io.modelcontextprotocol/skills extension: the
// capability, and the skills/list and skills/get methods. AddSkill
// registers it with the first skill.
type skillsExtension struct {
	BaseExtension
	server *Server
}

func (skillsExtension) Identifier() string { return skills.ExtensionID }

func (e skillsExtension) Methods() []Method {
	return []Method{
		CustomMethod("skills/list", e.server.listSkills),
		CustomMethod("skills/get", e.server.getSkill),
	}
}

// resourceURIs returns the URI of every resource AddSkill registers for
// skill.
func resourceURIs(skill *skills.Skill) []string {
	uris := []string{skills.FileURI(skill.Name(), "_manifest")}
	for file := range skill.Files() {
		uris = append(uris, skills.FileURI(skill.Name(), file))
	}
	return uris
}

// skillFileMIMEType returns the MIME type Python FastMCP gives a skill
// file: the one its extension names, without parameters, or
// application/octet-stream. Python registers .md as text/markdown, which
// not every system's MIME table has.
func skillFileMIMEType(file string) string {
	ext := path.Ext(file)
	if ext == ".md" {
		return "text/markdown"
	}
	mimeType, _, err := mime.ParseMediaType(mime.TypeByExtension(ext))
	if err != nil {
		return "application/octet-stream"
	}
	return mimeType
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
func (s *Server) listSkills(_ context.Context, params *skills.ListParams) (*skills.ListResult, error) {
	s.mu.Lock()
	entries := make([]skills.Entry, 0, len(s.skills))
	for _, skill := range s.skills {
		entries = append(entries, skill.Entry())
	}
	s.mu.Unlock()
	slices.SortFunc(entries, func(a, b skills.Entry) int { return cmp.Compare(a.URI, b.URI) })

	page, next, err := pageOf(entries, func(e skills.Entry) string { return e.URI }, params.Cursor, s.pageSize())
	if err != nil {
		return nil, err
	}
	return &skills.ListResult{Cacheable: s.cacheable(), Skills: page, NextCursor: next}, nil
}

// getSkill answers skills/get with the skill whose SKILL.md is at the
// requested URI.
func (s *Server) getSkill(_ context.Context, params *skills.GetParams) (*skills.GetResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, skill := range s.skills {
		if entry := skill.Entry(); entry.URI == params.URI {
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
	if s.cfg.cache != nil {
		c = *s.cfg.cache
	}
	c.CacheScope = cmp.Or(c.CacheScope, "public")
	return c
}
