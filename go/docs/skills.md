---
title: Skills
description: Ship Agent Skills with a server, so clients can read the instructions for a task alongside the tools that do it.
---

A tool description says what one tool does. It is the wrong place for how
to do a task that takes several tools: which to call first, what to check
between calls, and how to recover when one fails. An Agent Skill holds that
knowledge. It is a directory with a `SKILL.md` file, whose YAML frontmatter
gives the skill's name and a description of when to use it, and whose
Markdown body is the instructions. Files beside it, such as templates,
checklists, or reference pages, are part of the skill.

A FastMCP server can serve skills next to its tools, so every client that
connects gets the instructions for the server it is talking to, at the
version it is talking to. Skills are served under the
`io.modelcontextprotocol/skills` extension, and the URIs, digests, and
manifest match Python and TypeScript FastMCP byte for byte, so a skill moves
between servers and clients in any of the three languages unchanged.

## Build a skill

The `skills` package holds a skill as an immutable `*skills.Skill`. There are
three ways to build one, and each validates the skill the way Python FastMCP
does:

- The name is 1 to 64 lowercase letters, digits, or hyphens. It cannot start
  or end with a hyphen or contain two in a row.
- The description is 1 to 1,024 characters.
- A skill has at most 512 files and 16 MiB in all.

### From a directory in the binary

Most servers ship their skills inside the program with `embed`, and read
them with `skills.FromFS`. The directory's name must equal the `name` in its
`SKILL.md`. Symbolic links and other files that are not regular are errors,
so a skill never reaches outside its directory.

```go
// skillFiles holds the fastmcp-server skill that ships in this module, in
// the directory next to this file.
//
//go:embed fastmcp-server
var skillFiles embed.FS

func ExampleFromFS_embed() {
	s, err := skills.FromFS(skillFiles, "fastmcp-server")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(s.Name())
	// Output: fastmcp-server
}
```

`skills.FromFS` takes any `fs.FS`, so a test can pass an `fstest.MapFS`.
`skills.FromDir` reads a directory on disk with the same rules.

### From strings

`skills.New` builds a skill from its name, description, and `SKILL.md` body,
plus supporting files keyed by relative path. It writes the `SKILL.md`
itself, so the files must not include one:

```go
func ExampleNew() {
	s := skills.Must(skills.New("release-notes", "Write release notes from merged pull requests.",
		"# Release notes\n\nGroup changes by theme.\n",
		map[string][]byte{"template.md": []byte("## Highlights\n")}))
	for path, data := range s.Files() {
		fmt.Printf("%s: %d bytes\n", path, len(data))
	}
	// Output:
	// SKILL.md: 129 bytes
	// template.md: 14 bytes
}
```

`Files` returns an `iter.Seq2[string, []byte]`, not a map. It yields each
file's path and a copy of its bytes, sorted by path, and `SKILL.md` is one
of the files. To look up one file by path, collect the iterator into a map
with `maps.Collect`:

```go
func ExampleSkill_Files_lookup() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n",
		map[string][]byte{"checklist.md": []byte("- Tests pass\n")}))
	// Files is an iterator, so collect it into a map to look up one path.
	files := maps.Collect(s.Files())
	fmt.Printf("%q\n", files["checklist.md"])
	// Output: "- Tests pass\n"
}
```

### Must

Each constructor returns an error, and `skills.Must` turns that error into a
panic. Use it for skills built at program start, where an invalid skill is a
programming error that a test catches:

```go
func ExampleMust() {
	defer func() { fmt.Println("panic:", recover()) }()
	skills.Must(skills.New("Not A Name", "Review a pull request.", "", nil))
	// Output: panic: name must be 1-64 lowercase letters, digits, or hyphens; it cannot start or end with a hyphen or contain consecutive hyphens
}
```

## Serve it

`s.AddSkill` serves a skill on a server:

```go
func ExampleServer_AddSkill() {
	triage := skills.Must(skills.New("issue-triage", "Label and route new issues.",
		"# Issue triage\n\nRead the issue, then pick labels from labels.md.\n",
		map[string][]byte{"labels.md": []byte("- bug\n- feature\n")}))

	s := fastmcp.New("tracker")
	s.AddSkill(triage)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range entries[0].Resources {
		fmt.Println(r.URI)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// skill://issue-triage/SKILL.md
	// skill://issue-triage/labels.md
}
```

Add every skill before the server starts serving, which is the first call of
`Handler`, `Run`, `InMemory`, or `MCP`. `AddSkill` panics after that, because
it changes the capabilities the server advertises, and the SDK reads those
without a lock. Adding a skill under a name that is already served replaces
the earlier one, and the server logs a warning.

## What clients see

Each file of the skill is a resource at `skill://<name>/<path>`. Both parts
are percent-encoded as Python's `urllib.parse.quote(x, safe="/")` does, and
`skills.FileURI` returns the same URI:

```go
func ExampleFileURI() {
	fmt.Println(skills.FileURI("my skill", "a+b.md"))
	// Output: skill://my%20skill/a%2Bb.md
}
```

A client that speaks the skills extension calls two methods:

- `skills/list` returns an entry for every skill.
- `skills/get` returns the entry for one skill, by the URI of its `SKILL.md`.

An entry lists the skill's frontmatter and, for each file, its URI, size in
bytes, and SHA-256 digest, so a client can check what it reads:

```json
{
  "uri": "skill://review/SKILL.md",
  "frontmatter": {
    "description": "Review a pull request.",
    "name": "review"
  },
  "resources": [
    {
      "uri": "skill://review/SKILL.md",
      "digest": "sha256:771f7e636f81a248b6b577b9c10f0a9bda3842c68852a8a67d0fe984d23b10e1",
      "size": 78
    }
  ]
}
```

Both results carry `"resultType": "complete"` and the cache fields, as
Python FastMCP's do. `skills.ListResult` and `skills.GetResult` send them
even when you marshal one yourself, with Python's default `cacheScope` of
`"private"` when none is set:

```go
func ExampleListResult_MarshalJSON() {
	out, err := json.Marshal(skills.ListResult{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(out))
	// Output: {"ttlMs":0,"cacheScope":"private","skills":[],"resultType":"complete"}
}
```

The server also serves a `skill://<name>/_manifest` resource, which lists the
files in the JSON that Python FastMCP's client reads. `Skill.Manifest`
returns those bytes. A resource you add later at one of a skill's URIs
replaces that file, and the server logs a warning, as for any component
registered twice.

## Read skills with the client

The [client](client.md) has a method for each step. `c.ListSkills` and
`c.GetSkill` return entries:

```go
func ExampleClient_ListSkills() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newSkillServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	entries, err := c.ListSkills(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range entries {
		fmt.Println(e.URI, e.Frontmatter["description"])
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: skill://release-notes/SKILL.md Write release notes from merged pull requests.
}
```

`c.ReadSkill` reads every file of a skill and returns it as a
`*skills.Skill`. It checks the entry's file count and total size against the
limits before it reads any file, stops as soon as a file it reads is larger
than the entry promised, and fails when a file does not have the size and
digest the entry promised:

```go
func ExampleClient_ReadSkill() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newSkillServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	skill, err := c.ReadSkill(ctx, "skill://release-notes/SKILL.md")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(skill.Name())
	for path, data := range skill.Files() {
		fmt.Println(path, len(data))
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// release-notes
	// SKILL.md 126
	// template.md 14
}
```

These methods return `client.ErrNoSkillsExtension` when the server does not
advertise the extension.

To install a skill that a client read, write it to disk with `WriteDir`. The
directory's name must be the skill's name, so `FromDir` can read it back, and
the directory must not exist yet:

```go
func ExampleSkill_WriteDir() {
	s := skills.Must(skills.New("review", "Review a pull request.", "Read the diff first.\n",
		map[string][]byte{"checklist.md": []byte("- Tests pass\n")}))

	root, err := os.MkdirTemp("", "skills")
	if err != nil {
		log.Fatal(err)
	}
	// The directory's name must be the skill's name, so FromDir can read
	// it back.
	dir := filepath.Join(root, s.Name())
	if err = s.WriteDir(dir); err != nil {
		log.Fatal(err)
	}

	back, err := skills.FromDir(dir)
	if err != nil {
		log.Fatal(err)
	}
	for path := range back.Files() {
		fmt.Println(path)
	}

	if err := os.RemoveAll(root); err != nil {
		log.Fatal(err)
	}
	// Output:
	// SKILL.md
	// checklist.md
}
```

## Interoperability

Python FastMCP's client sends `skills/list` and `skills/get` only when the
client opts into the skills extension. Without it, `list_skills`,
`get_skill`, and `read_skill` raise
`RuntimeError: This client did not opt into the Skills extension`. Pass
`SkillsClientExtension` when you build the client:

```python
import asyncio

from fastmcp import Client
from fastmcp.skills.client import SkillsClientExtension


async def main() -> None:
    async with Client("http://127.0.0.1:8000/mcp", extensions=[SkillsClientExtension()]) as client:
        for entry in await client.list_skills():
            print(entry.uri)
        skill = await client.read_skill("skill://issue-triage/SKILL.md")
        print(skill)


asyncio.run(main())
```

Against `examples/kitchen-sink` served over HTTP, it prints:

```text
skill://issue-triage/SKILL.md
Skill(name='issue-triage', files=2)
```

The `fastmcp list --skills` command opts in for you.


The repository's interop tests serve a skill from Go and read it with Python
FastMCP's client, and the other way around, over stdio. The fixtures cover a
byte-order mark and CRLF line endings in `SKILL.md`, a space and a plus sign
in file names, and a file that is not UTF-8.
[CONTRIBUTING.md](../CONTRIBUTING.md) says how to run them.
