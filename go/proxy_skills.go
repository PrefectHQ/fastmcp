package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/responsecache"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// WithProxySkills makes the provider a source of the backend's skills, as
// Python FastMCP's ProxyProvider(skills=True) is: add it with
// [Server.AddSkillsProvider], and skills/list and skills/get on the front
// server include the skills the backend's skills/list describes. The
// provider reads each skill's files from the backend and checks them
// against the backend's entry, and leaves out a skill whose files do not
// match it or that has more than 512 files or 16 MiB. It reads at most
// 1,000 skills and 64 MiB in all, and leaves out the skills past that.
// It lists the backend's skills again after the time [WithProxyCacheTTL]
// sets, and reads again only the skills whose entries changed.
func WithProxySkills() ProxyOption {
	return func(p *ProxyProvider) { p.skills = true }
}

// Limits on one backend skill, as the client package's ReadSkill sets
// them, and on all of them, so a backend cannot make the proxy read and
// hold without end.
const (
	maxProxySkillFiles      = 512
	maxProxySkillBytes      = 16 << 20
	maxProxySkills          = 1_000
	maxProxySkillTotalBytes = 64 << 20
)

// A proxiedSkill is one of the backend's skills, the path it is served
// at, and the entry it was read from.
type proxiedSkill struct {
	path  string
	skill *skills.Skill
	entry skills.Entry
}

// Skills returns the backend's skills when [WithProxySkills] made the
// provider a skill source, and none otherwise.
func (p *ProxyProvider) Skills(ctx context.Context) (map[string]*skills.Skill, error) {
	if !p.skills {
		return nil, nil
	}
	responsecache.PreventStorage(ctx)
	found, fresh := p.skillCache.get(p.ttl)
	if !fresh {
		generation := p.skillCache.begin()
		var err error
		found, err = p.readSkills(ctx)
		if err != nil {
			return nil, err
		}
		p.skillCache.put(generation, found)
	}
	catalog := make(map[string]*skills.Skill, len(found))
	for _, s := range found {
		catalog[s.path] = s.skill
	}
	return catalog, nil
}

// readSkills reads the skills the backend lists, on one connection. A
// skill whose entry equals the one an earlier read used is that read's
// skill, since the entry holds each file's digest.
func (p *ProxyProvider) readSkills(ctx context.Context) ([]*proxiedSkill, error) {
	p.mu.Lock()
	known := p.skillsRead
	p.mu.Unlock()
	var found []*proxiedSkill
	err := p.do(ctx, func(b *backendSession, _ *frontCall) error {
		entries, err := listSkills(ctx, b.cs)
		if err != nil {
			return err
		}
		for _, e := range budgetSkills(entries, maxProxySkills, maxProxySkillTotalBytes) {
			if s := known[e.URI]; s != nil && sameEntry(s.entry, e) {
				found = append(found, s)
			} else if s, ok := readSkill(ctx, b.cs, e); ok {
				found = append(found, s)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	read := make(map[string]*proxiedSkill, len(found))
	for _, s := range found {
		read[s.entry.URI] = s
	}
	p.mu.Lock()
	p.skillsRead = read
	p.mu.Unlock()
	return found, nil
}

// sameEntry reports whether a and b describe the same skill: the same
// URI, frontmatter, and files with the same sizes and digests.
func sameEntry(a, b skills.Entry) bool {
	return a.URI == b.URI && slices.Equal(a.Resources, b.Resources) && sameJSONObject(a.Frontmatter, b.Frontmatter)
}

// sameJSONObject reports whether a and b encode to the same JSON.
// encoding/json sorts map keys, so equal maps encode alike.
func sameJSONObject(a, b map[string]any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// budgetSkills returns the entries the provider reads, in the backend's
// order: those with at most maxProxySkillFiles files and
// maxProxySkillBytes, while the entries kept number at most maxCount and
// promise at most maxBytes in all. It counts the sizes the entries
// promise, which FromEntry holds each file to.
func budgetSkills(entries []skills.Entry, maxCount int, maxBytes int64) []skills.Entry {
	var kept []skills.Entry
	left := maxBytes
	for _, e := range entries {
		if len(kept) == maxCount {
			break
		}
		size, ok := promisedSize(e)
		if !ok || size > left {
			continue
		}
		left -= size
		kept = append(kept, e)
	}
	return kept
}

// promisedSize returns the bytes e's files promise, or false for a skill
// past the limits on one skill. A size is compared with what is left of
// the limit, since a sum could wrap around.
func promisedSize(e skills.Entry) (int64, bool) {
	if len(e.Resources) > maxProxySkillFiles {
		return 0, false
	}
	left := int64(maxProxySkillBytes)
	for _, r := range e.Resources {
		size := max(r.Size, 0)
		if size > left {
			return 0, false
		}
		left -= size
	}
	return maxProxySkillBytes - left, true
}

// listSkills returns the entries of the backend's skills/list, on at most
// maxProxyListPages pages. A backend without the skills extension has
// none.
func listSkills(ctx context.Context, cs *mcp.ClientSession) ([]skills.Entry, error) {
	if caps := cs.InitializeResult().Capabilities; caps == nil || caps.Extensions[skills.ExtensionID] == nil {
		return nil, nil
	}
	var entries []skills.Entry
	params := &skills.ListParams{}
	for range maxProxyListPages {
		res, err := mcp.CallCustomMethod[*skills.ListParams, *skills.ListResult](ctx, cs, "skills/list", params)
		if err != nil {
			return nil, err
		}
		entries = append(entries, res.Skills...)
		if res.NextCursor == "" {
			return entries, nil
		}
		params = &skills.ListParams{Cursor: res.NextCursor}
	}
	return nil, fmt.Errorf("fastmcp: the proxy's backend lists more than %d pages for skills/list", maxProxyListPages)
}

// readSkill reads the files of the skill e describes and returns it, or
// false for a skill the provider leaves out.
func readSkill(ctx context.Context, cs *mcp.ClientSession, e skills.Entry) (*proxiedSkill, bool) {
	path, ok := strings.CutSuffix(strings.TrimPrefix(e.URI, "skill://"), "/SKILL.md")
	if !ok {
		return nil, false
	}
	files := make(map[string][]byte, len(e.Resources))
	for _, r := range e.Resources {
		res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: r.URI})
		if err != nil || len(res.Contents) == 0 {
			return nil, false
		}
		content := res.Contents[0].Blob
		if content == nil {
			content = []byte(res.Contents[0].Text)
		}
		files[r.URI] = content
	}
	s, err := skills.FromEntry(e, files)
	if err != nil {
		return nil, false
	}
	return &proxiedSkill{path: path, skill: s, entry: e}, true
}
