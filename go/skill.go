package fastmcp

import (
	"cmp"
	"context"
	"encoding/base64"
	"mime"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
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
// first call of Handler, Run, InMemory, or MCP, because the SDK reads the
// capabilities that AddSkill changes without a lock.
func (s *Server) AddSkill(skill *skills.Skill) {
	name := skill.Name()
	// The check and the change to the capabilities happen under one lock,
	// which markServing also takes, so serving cannot start between them.
	s.mu.Lock()
	if s.serving.Load() {
		s.mu.Unlock()
		panic("fastmcp: AddSkill after the server started serving")
	}
	s.caps.AddExtension(skills.ExtensionID, nil)
	old := s.skills[name]
	s.skills[name] = skill
	s.mu.Unlock()

	s.register("skill", name)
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

	must.OK(mcp.AddReceivingCustomMethod(s.mcp, "skills/list", s.listSkills))
	must.OK(mcp.AddReceivingCustomMethod(s.mcp, "skills/get", s.getSkill))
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
// URI order, at most the server's page size. The cursor is the last URI of
// the previous page, base64-encoded so clients treat it as opaque, as the
// SDK's cursors for tools are. Paging by URI rather than by position means
// a skill added between two pages does not shift the next page.
func (s *Server) listSkills(_ context.Context, _ *mcp.ServerSession, params *skills.ListParams) (*skills.ListResult, error) {
	after, err := base64.RawURLEncoding.DecodeString(params.Cursor)
	if err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid skills/list cursor"}
	}
	s.mu.Lock()
	entries := make([]skills.Entry, 0, len(s.skills))
	for _, skill := range s.skills {
		if entry := skill.Entry(); entry.URI > string(after) {
			entries = append(entries, entry)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(entries, func(a, b skills.Entry) int { return cmp.Compare(a.URI, b.URI) })

	res := &skills.ListResult{Cacheable: s.cacheable(), Skills: entries}
	if size := cmp.Or(s.cfg.pageSize, mcp.DefaultPageSize); len(entries) > size {
		res.Skills = entries[:size]
		res.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(entries[size-1].URI))
	}
	return res, nil
}

// getSkill answers skills/get with the skill whose SKILL.md is at the
// requested URI.
func (s *Server) getSkill(_ context.Context, _ *mcp.ServerSession, params *skills.GetParams) (*skills.GetResult, error) {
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
