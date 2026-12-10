package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// ErrNoSkillsExtension is returned by the skills methods when the server
// does not advertise the io.modelcontextprotocol/skills extension.
var ErrNoSkillsExtension = errors.New("the server does not advertise the skills extension")

// The limits Python and TypeScript FastMCP apply to one skill. The skills
// package applies them again to the files it is given, but ReadSkill
// checks the sizes skills/get promises first, so that it does not download
// a skill it would refuse.
const (
	maxSkillFiles = 512
	maxSkillBytes = 16 * 1024 * 1024
)

// addSkillMethods lets c send skills/list and skills/get, which the SDK
// sends only when they are registered on the client.
func addSkillMethods(c *mcp.Client) {
	must.OK(mcp.AddSendingCustomMethod[*skills.ListParams, *skills.ListResult](c, "skills/list"))
	must.OK(mcp.AddSendingCustomMethod[*skills.GetParams, *skills.GetResult](c, "skills/get"))
}

// requireSkills returns [ErrNoSkillsExtension] when the server did not
// advertise the skills extension.
func (c *Client) requireSkills() error {
	caps := c.session.InitializeResult().Capabilities
	if caps == nil || caps.Extensions[skills.ExtensionID] == nil {
		return ErrNoSkillsExtension
	}
	return nil
}

// ListSkills returns the entry of every skill the server serves, following
// skills/list from page to page until the server sends no next cursor. It
// fails when the server sends the same cursor twice.
func (c *Client) ListSkills(ctx context.Context) ([]skills.Entry, error) {
	if err := c.requireSkills(); err != nil {
		return nil, err
	}
	var entries []skills.Entry
	params := &skills.ListParams{}
	// A server that sends a cursor twice would page forever, so a repeat
	// is an error, as it is in Python FastMCP's client.
	seen := map[string]bool{}
	for {
		res, err := mcp.CallCustomMethod[*skills.ListParams, *skills.ListResult](ctx, c.session, "skills/list", params)
		if err != nil {
			return nil, err
		}
		entries = append(entries, res.Skills...)
		if res.NextCursor == "" {
			return entries, nil
		}
		if seen[res.NextCursor] {
			return nil, fmt.Errorf("skills/list sent the cursor %q twice", res.NextCursor)
		}
		seen[res.NextCursor] = true
		params = &skills.ListParams{Cursor: res.NextCursor}
	}
}

// GetSkill returns the entry of the skill whose SKILL.md is at uri.
func (c *Client) GetSkill(ctx context.Context, uri string) (skills.Entry, error) {
	if err := c.requireSkills(); err != nil {
		return skills.Entry{}, err
	}
	res, err := mcp.CallCustomMethod[*skills.GetParams, *skills.GetResult](ctx, c.session, "skills/get", &skills.GetParams{URI: uri})
	if err != nil {
		return skills.Entry{}, err
	}
	return res.Skill, nil
}

// ReadSkill reads every file of the skill whose SKILL.md is at uri and
// returns the skill. It fails when the entry from skills/get is for
// another URI or lists more than 512 files or 16 MiB, before it reads any
// file; as soon as a file it reads is larger than the entry promised; and
// when a file does not have the size and SHA-256 digest the entry
// promised.
func (c *Client) ReadSkill(ctx context.Context, uri string) (*skills.Skill, error) {
	entry, err := c.GetSkill(ctx, uri)
	if err != nil {
		return nil, err
	}
	if entry.URI != uri {
		return nil, fmt.Errorf("skills/get for %q returned the skill at %q", uri, entry.URI)
	}
	if len(entry.Resources) > maxSkillFiles {
		return nil, fmt.Errorf("skill %q lists %d files; a skill may have at most %d", uri, len(entry.Resources), maxSkillFiles)
	}
	if !withinSkillBytes(entry.Resources) {
		return nil, fmt.Errorf("skill %q lists more than %d bytes; a skill may have at most %d", uri, maxSkillBytes, maxSkillBytes)
	}
	files := make(map[string][]byte, len(entry.Resources))
	for _, r := range entry.Resources {
		content, err := c.readSkillFile(ctx, r.URI)
		if err != nil {
			return nil, err
		}
		// Checked as each file arrives, so a server that sends more than
		// its entry promised gets no further reads.
		if int64(len(content)) > r.Size {
			return nil, fmt.Errorf("skill file %q is %d bytes; its entry lists %d", r.URI, len(content), r.Size)
		}
		files[r.URI] = content
	}
	return skills.FromEntry(entry, files)
}

// withinSkillBytes reports whether the sizes resources list add up to at
// most maxSkillBytes. It compares each size with what is left of the limit
// rather than summing, because a sum of sizes near math.MaxInt64 would
// wrap around.
func withinSkillBytes(resources []skills.Resource) bool {
	left := int64(maxSkillBytes)
	for _, r := range resources {
		// A negative size is refused by skills.FromEntry; here it must
		// not make room for another file.
		size := max(r.Size, 0)
		if size > left {
			return false
		}
		left -= size
	}
	return true
}

// readSkillFile returns the bytes of the skill file at uri, which the
// server sends as one text or blob block.
func (c *Client) readSkillFile(ctx context.Context, uri string) ([]byte, error) {
	res, err := c.ReadResource(ctx, uri)
	if err != nil {
		return nil, err
	}
	if len(res.Contents) != 1 {
		return nil, fmt.Errorf("skill file %q has %d content blocks; want 1", uri, len(res.Contents))
	}
	if blob := res.Contents[0].Blob; blob != nil {
		return blob, nil
	}
	return []byte(res.Contents[0].Text), nil
}
