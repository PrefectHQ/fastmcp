package client_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// interopSkill has the files that trip up a careless reader: a byte-order
// mark, CRLF line endings, binary bytes, text that is not UTF-8, and names
// that need escaping.
func interopSkill(t *testing.T) *skills.Skill {
	t.Helper()
	s, err := skills.New("interop", "Files that must survive the trip.", "# Interop\n", map[string][]byte{
		"bom.md":      []byte("\xef\xbb\xbf# BOM\n"),
		"crlf.txt":    []byte("one\r\ntwo\r\n"),
		"logo.png":    {0x89, 'P', 'N', 'G', 0, 0xff},
		"latin1.txt":  {'c', 'a', 'f', 0xe9},
		"a b.md":      []byte("space"),
		"a+b.md":      []byte("plus"),
		"ref/deep.md": []byte("nested"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func skillServer(t *testing.T, skill ...*skills.Skill) *fastmcp.Server {
	t.Helper()
	s := fastmcp.New("skills")
	for _, sk := range skill {
		s.AddSkill(sk)
	}
	return s
}

func filesOf(s *skills.Skill) map[string][]byte {
	return maps.Collect(s.Files())
}

func entryJSON(t *testing.T, e skills.Entry) string {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestReadSkillRoundTrip(t *testing.T) {
	t.Parallel()
	want := interopSkill(t)
	c := connect(t, skillServer(t, want))

	got, err := c.ReadSkill(t.Context(), "skill://interop/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	if !maps.EqualFunc(filesOf(got), filesOf(want), bytes.Equal) {
		t.Fatalf("got files %q, want %q", filesOf(got), filesOf(want))
	}
}

func TestListAndGetSkillReturnTheEntries(t *testing.T) {
	t.Parallel()
	skill := interopSkill(t)
	c := connect(t, skillServer(t, skill))

	list, err := c.ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.GetSkill(t.Context(), "skill://interop/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	want := entryJSON(t, skill.Entry())
	if len(list) != 1 || entryJSON(t, list[0]) != want || entryJSON(t, got) != want {
		t.Fatalf("list %v, get %v, want %s", list, got, want)
	}
}

func TestListSkillsFollowsEveryPage(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills", fastmcp.WithPageSize(1))
	for _, name := range []string{"charlie", "alpha", "bravo"} {
		s.AddSkill(skills.Must(skills.New(name, "The "+name+" skill.", "# "+name+"\n", nil)))
	}

	list, err := connect(t, s).ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	uris := make([]string, 0, len(list))
	for _, e := range list {
		uris = append(uris, e.URI)
	}
	want := []string{"skill://alpha/SKILL.md", "skill://bravo/SKILL.md", "skill://charlie/SKILL.md"}
	if !slices.Equal(uris, want) {
		t.Fatalf("got %q, want %q", uris, want)
	}
}

func TestListSkillsRefusesARepeatedCursor(t *testing.T) {
	t.Parallel()
	caps := &mcp.ServerCapabilities{}
	caps.AddExtension(skills.ExtensionID, nil)
	s := mcp.NewServer(&mcp.Implementation{Name: "hand-built", Version: "1"}, &mcp.ServerOptions{Capabilities: caps})
	err := mcp.AddReceivingCustomMethod(s, "skills/list",
		func(context.Context, *mcp.ServerSession, *skills.ListParams) (*skills.ListResult, error) {
			return &skills.ListResult{NextCursor: "again"}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(t.Context(), memoryTransport(t, s))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	_, err = c.ListSkills(t.Context())

	if want := `skills/list sent the cursor "again" twice`; err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestGetSkillRefusesAnUnknownURI(t *testing.T) {
	t.Parallel()
	c := connect(t, skillServer(t, interopSkill(t)))

	_, err := c.GetSkill(t.Context(), "skill://nope/SKILL.md")

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "Unknown skill URI: skill://nope/SKILL.md" {
		t.Fatalf("got %v", err)
	}
}

func TestSkillMethodsNeedTheExtension(t *testing.T) {
	t.Parallel()
	c := connect(t, fastmcp.New("no skills"))
	calls := map[string]func() error{
		"ListSkills": func() error { _, err := c.ListSkills(t.Context()); return err },
		"GetSkill":   func() error { _, err := c.GetSkill(t.Context(), "skill://x/SKILL.md"); return err },
		"ReadSkill":  func() error { _, err := c.ReadSkill(t.Context(), "skill://x/SKILL.md"); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := call(); !errors.Is(err, client.ErrNoSkillsExtension) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestSkillMethodsFailOnAClosedClient(t *testing.T) {
	t.Parallel()
	c := connect(t, skillServer(t, interopSkill(t)))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	calls := map[string]func() error{
		"ListSkills": func() error { _, err := c.ListSkills(t.Context()); return err },
		"GetSkill":   func() error { _, err := c.GetSkill(t.Context(), "skill://interop/SKILL.md"); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := call(); !errors.Is(err, mcp.ErrConnectionClosed) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// servedSkill is what a hand-built server answers: the skills/get entry,
// and the content blocks of each resource by URI.
type servedSkill struct {
	entry    skills.Entry
	contents map[string][]*mcp.ResourceContents
}

// honest serves skill as a FastMCP server would, with every file as text.
func honest(skill *skills.Skill) servedSkill {
	served := servedSkill{entry: skill.Entry(), contents: map[string][]*mcp.ResourceContents{}}
	for file, content := range skill.Files() {
		uri := skills.FileURI(skill.Name(), file)
		served.contents[uri] = []*mcp.ResourceContents{{URI: uri, Text: string(content)}}
	}
	return served
}

// handBuiltServer answers skills/get with served's entry whatever the URI,
// and serves served's contents as resources.
func handBuiltServer(t *testing.T, served servedSkill) mcp.Transport {
	t.Helper()
	caps := &mcp.ServerCapabilities{Resources: &mcp.ResourceCapabilities{}}
	caps.AddExtension(skills.ExtensionID, nil)
	s := mcp.NewServer(&mcp.Implementation{Name: "hand-built", Version: "1"}, &mcp.ServerOptions{Capabilities: caps})
	err := mcp.AddReceivingCustomMethod(s, "skills/get",
		func(context.Context, *mcp.ServerSession, *skills.GetParams) (*skills.GetResult, error) {
			return &skills.GetResult{Skill: served.entry}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	for uri, contents := range served.contents {
		s.AddResource(&mcp.Resource{URI: uri, Name: uri},
			func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Contents: contents}, nil
			})
	}
	return memoryTransport(t, s)
}

func small(t *testing.T) *skills.Skill {
	t.Helper()
	s, err := skills.New("small", "A small skill.", "# Small\n", map[string][]byte{"notes.md": []byte("notes")})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func digestOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestReadSkillRefusesWhatTheEntryDoesNotPromise(t *testing.T) {
	t.Parallel()
	notes := skills.FileURI("small", "notes.md")
	cases := map[string]struct {
		change func(*servedSkill)
		want   string
	}{
		"digest mismatch": {
			func(s *servedSkill) { s.entry.Resources[1].Digest = digestOf("other") },
			`skill file "notes.md" does not match its manifest digest`,
		},
		"entry for another URI": {
			func(s *servedSkill) { s.entry.URI = "skill://other/SKILL.md" },
			`skills/get for "skill://small/SKILL.md" returned the skill at "skill://other/SKILL.md"`,
		},
		"too many files": {
			func(s *servedSkill) {
				s.entry.Resources = make([]skills.Resource, 513)
				s.contents = nil
			},
			"lists 513 files; a skill may have at most 512",
		},
		"too many bytes": {
			func(s *servedSkill) {
				s.entry.Resources[0].Size = -1
				s.entry.Resources[1].Size = 16*1024*1024 + 1
				s.contents = nil
			},
			"lists more than 16777216 bytes; a skill may have at most 16777216",
		},
		"sizes whose sum overflows": {
			func(s *servedSkill) {
				s.entry.Resources[0].Size = math.MaxInt64
				s.entry.Resources[1].Size = math.MaxInt64
				s.contents = nil
			},
			"lists more than 16777216 bytes; a skill may have at most 16777216",
		},
		"file larger than its entry lists": {
			func(s *servedSkill) {
				skillMD := s.entry.Resources[0].URI
				s.contents[skillMD][0].Text += "and more"
				// The read stops at the first file, so the missing second
				// one is never asked for.
				delete(s.contents, notes)
			},
			`skill file "skill://small/SKILL.md" is`,
		},
		"two content blocks": {
			func(s *servedSkill) { s.contents[notes] = append(s.contents[notes], s.contents[notes][0]) },
			`skill file "skill://small/notes.md" has 2 content blocks; want 1`,
		},
		"missing file": {
			func(s *servedSkill) { delete(s.contents, notes) },
			"Resource not found",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			served := honest(small(t))
			tc.change(&served)
			c, err := client.Connect(t.Context(), handBuiltServer(t, served))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })

			_, err = c.ReadSkill(t.Context(), "skill://small/SKILL.md")

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReadSkillFromAHandBuiltServer(t *testing.T) {
	t.Parallel()
	want := small(t)
	c, err := client.Connect(t.Context(), handBuiltServer(t, honest(want)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	got, err := c.ReadSkill(t.Context(), "skill://small/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	if !maps.EqualFunc(filesOf(got), filesOf(want), bytes.Equal) {
		t.Fatalf("got files %q", filesOf(got))
	}
}
