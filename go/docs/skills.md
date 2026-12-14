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

The skills extension serves `skills/list`, `skills/get`, and
`resources/directory/read`. If another extension has its identifier or serves
any of those methods, `AddSkill`, `AddSkillsProvider`, and `Mount` of a server
with skills panic before installing any skills methods. If you recover,
the server still serves the original extension.

## Serve a directory of skills

A server that ships its skills inside the binary uses `AddSkill`. A server
that reads skills from disk uses a `SkillsDirectoryProvider`, which serves
every skill folder below one or more root directories:

```go
provider, err := fastmcp.NewSkillsDirectoryProvider(
	[]string{"/etc/acme/skills", "/usr/share/acme/skills"},
	fastmcp.SkillsReloadOnRequest(),
)
if err != nil {
	log.Fatal(err)
}

s := fastmcp.New("acme")
s.AddSkillsProvider(provider)
```

A folder that holds a `SKILL.md` is a skill, and its subfolders belong to it.
The skill is served at its path relative to its root, so
`/etc/acme/skills/ops/deploy/SKILL.md` is at `skill://ops/deploy/SKILL.md`.
`skills.Scan` does the reading, and the rules are Python FastMCP's:

- Each folder must be a valid skill, and its name must equal the `name` in
  its `SKILL.md`. An invalid folder is an error from
  `NewSkillsDirectoryProvider`, naming every such folder, so a server never
  starts with skills missing.
- The scan visits folders depth first, in name order within each folder.
  It skips hidden folders such as `.git`. The file system determines how
  deep a path can be.
- A symbolic link is followed only when it points at a skill folder.
  Inside a skill folder, files are read through an `os.Root`, so a file
  swapped for a link while the folder is read is refused, never read from
  outside the folder.
- When a path is below more than one root, the first root wins. A root that
  does not exist holds no skills, and a leading `~` is the home directory.

The folders are read once, when the provider is built.
`SkillsReloadOnRequest` reads them again on every request, so edits show up
while you work on a skill. When that read finds an invalid folder, the
provider logs the error and keeps serving the last valid skills.
`provider.Reload` reads the folders on demand and returns the error instead.
Reloads run one at a time, so the skills served are those of the reload
that started last, and requests that arrive while a reload runs share it.
When a reload finds skills that differ from the ones served, the server
the provider was added to sends `notifications/resources/list_changed`.

`AddSkillsProvider` adds the provider as `AddProvider` does, and registers the
skills extension, so `skills/list`, `skills/get`, and
`resources/directory/read` include its skills. A provider added with
`AddProvider` alone serves its files as resources, and the extension's
methods see its skills too once something has registered the extension, but
only `AddSkillsProvider` registers it. Registering the extension changes the
server's capabilities, so it must happen before the server starts serving,
and `AddSkillsProvider` panics after that. A server that already has the
extension, from `AddSkill` or an earlier `AddSkillsProvider`, takes
another provider at any time.

The server's own `AddSkill` skills come first, then each provider's in the
order added. The first skill at a path wins, as a whole: the files only a
later source has at that path are not in `resources/list`, not in
`resources/directory/read`, and not readable, so an entry always describes the files a read
returns. Python FastMCP omits a path that two sources serve; the Go server
serves the first. A later skill whose path lies inside an earlier skill's,
or around it, is left out with a warning, as `skills.Scan` leaves out a
nested folder. A loader that fails makes reads of `skill://` URIs fail
with its error, which the server logs.

A loader that returns different skills over time changes `resources/list`
without telling subscribed clients; call `NotifyResourcesChanged` when it
does.

### Coding assistants

Each assistant has a function that serves the skills in its own directory,
at the location Python FastMCP's provider for it uses:

| Function | Directories |
| --- | --- |
| `ClaudeSkillsProvider` | `~/.claude/skills` |
| `CursorSkillsProvider` | `~/.cursor/skills` |
| `VSCodeSkillsProvider`, `CopilotSkillsProvider` | `~/.copilot/skills` |
| `CodexSkillsProvider` | `/etc/codex/skills`, then `~/.codex/skills` |
| `GeminiSkillsProvider` | `~/.gemini/skills` |
| `GooseSkillsProvider` | `~/.config/agents/skills` |
| `OpenCodeSkillsProvider` | `~/.config/opencode/skills` |

Each returns a `*SkillsDirectoryProvider` and takes the same options. They
build on the strict provider, so a folder there that is not a valid skill is
an error, where Python's deprecated providers for these assistants skip it.

```go
provider, err := fastmcp.ClaudeSkillsProvider()
if err != nil {
	log.Fatal(err)
}

s := fastmcp.New("my skills")
s.AddSkillsProvider(provider)
```

### Skills from another source

A `SkillCatalogProvider` serves whatever its loader returns, keyed by the
path each skill is served under. The last segment of a path is the skill's
name, and no path lies inside another skill's. The loader runs on every
request that needs the skills, so it can read a database or an object store
and return what is there now:

```go
provider := fastmcp.NewSkillCatalogProvider(func(context.Context) (map[string]*skills.Skill, error) {
	runbook := skills.Must(skills.New("runbook", "Handle an incident.", "Page the on-call.\n", nil))
	return map[string]*skills.Skill{"ops/runbook": runbook}, nil
})

s := fastmcp.New("acme")
s.AddSkillsProvider(provider)
```

A loader that fails, panics, or returns paths that break those rules,
leaves its skills out of the lists and logs a warning, as a provider whose
list fails does; the server's other skills and resources are served as
before.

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

A client that speaks the skills extension calls these methods:

- `skills/list` returns an entry for every skill.
- `skills/get` returns the entry for one skill, by the URI of its `SKILL.md`.
- `resources/directory/read` lists the children of a directory, described
  below.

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

The server declares `directoryRead` in the extension's settings and answers
`resources/directory/read`, which lists the direct children of a directory in
the skill namespace. The directories are every skill's folder and every folder
below it, and the folders on the way to a skill whose path has more than one
segment, such as `skill://ops` for `skill://ops/deploy`:

```json
{
  "resultType": "complete",
  "resources": [
    {
      "uri": "skill://ops/deploy/SKILL.md",
      "name": "SKILL.md",
      "description": "Deploy a service.",
      "mimeType": "text/markdown"
    },
    {
      "uri": "skill://ops/deploy/scripts",
      "name": "scripts",
      "mimeType": "inode/directory"
    }
  ],
  "ttlMs": 0,
  "cacheScope": "public"
}
```

A directory URI has no trailing slash. A child that is a directory has the
MIME type `inode/directory`, and a client descends by reading it. The
children are in URI order and are paged by the server's page size, as the
other lists are. A URI that is a file, names nothing the server serves, or is
not a valid directory URI is error -32602. `skills.ReadDirectory` computes
the listing for any `map[string]*skills.Skill`. Python FastMCP does not
serve or send this method yet, so it is the Go server and the interop test's
own Python models that exercise it.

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
in file names, and a file that is not UTF-8. They also serve a directory of
skills from Go with a `SkillsDirectoryProvider` and read it with Python's
client, read a directory that Python's `SkillsDirectoryProvider` serves with
Go's client, and send `resources/directory/read` from Python with the same
wire models Python uses for `skills/list`.
[CONTRIBUTING.md](../CONTRIBUTING.md) says how to run them.
