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
manifest match Python FastMCP byte for byte, so a skill moves between
servers and clients in either language unchanged.

## Build a skill

`fastmcp::skills::Skill` holds a skill: the exact bytes of its `SKILL.md`
and of every other file, by relative path. A `Skill` never changes after it
is built. There are three ways to build one, and each validates the skill
the way Python FastMCP does:

- The name is 1 to 64 lowercase letters, digits, or hyphens. It cannot start
  or end with a hyphen or contain two in a row.
- The description is 1 to 1,024 characters.
- The optional frontmatter fields have the types the Agent Skills
  specification gives them: `license` and `compatibility` are strings, the
  second of 1 to 500 characters; `allowed-tools` is a string or a list of
  strings; and `metadata` is a mapping.
- Every path is a relative POSIX path with no `.`, `..`, or empty segment.
- A skill has at most 512 files and 16 MiB in all.

A skill that breaks a rule is a `SkillError`, whose message names the rule.
`fastmcp::Error` converts from it, so `?` works in a function that builds a
server.

### From strings

`Skill::new` takes the skill's name, description, and the body of its
`SKILL.md`, and writes the `SKILL.md` itself. `.file(path, content)` adds a
supporting file, from a string or from bytes:

```rust
use fastmcp::skills::Skill;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let notes = Skill::new(
        "release-notes",
        "Write release notes from merged pull requests.",
        "# Release notes\n\nGroup changes by theme, using template.md.\n",
    )?
    .file("template.md", "## Highlights\n")?;

    let paths: Vec<&str> = notes.files().keys().map(String::as_str).collect();
    assert_eq!(paths, ["SKILL.md", "template.md"]);
    assert_eq!(notes.description(), "Write release notes from merged pull requests.");
    Ok(())
}
```

`.file` refuses `SKILL.md`, because `Skill::new` already wrote it.

### From files

`Skill::from_files` takes every file, `SKILL.md` included, as pairs of a
relative path and its contents. Use it when you have a `SKILL.md` with
frontmatter of its own, such as one compiled into the program with
`include_str!` or `include_bytes!`, so the binary carries its skills with
it:

```rust
use fastmcp::skills::Skill;

const SKILL_MD: &str = "---
name: issue-triage
description: Assign an incoming bug report to the team that owns it.
license: Apache-2.0
---

Check for duplicates. For a new issue, choose an owner from routing.md.
";

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let triage = Skill::from_files([
        ("SKILL.md", SKILL_MD),
        ("routing.md", "Login failures go to Identity.\n"),
    ])?;

    assert_eq!(triage.name(), "issue-triage");
    assert_eq!(triage.frontmatter()["license"], "Apache-2.0");
    Ok(())
}
```

The frontmatter is read from the `---` lines at the start of `SKILL.md`. A
byte-order mark and CRLF line endings are allowed, and the bytes are served
as they are.

### From a directory

`Skill::from_directory` reads a skill from a directory on disk, once, when
you call it. The directory's name must equal the `name` in its `SKILL.md`.
Symbolic links and special files are errors, so a skill never reaches
outside its directory, and so is a file name that is not UTF-8. Each file's
size is checked against the 512-file and 16 MiB limits before the file is
read, so an oversized file fails without being loaded into memory. A relative path is resolved against the process's
working directory, so this example builds the path from the crate's
manifest directory, which does not change with where the program runs:

```rust no_run
use fastmcp::{FastMCP, skills::Skill};

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    let dir = concat!(env!("CARGO_MANIFEST_DIR"), "/skills/fastmcp-server");
    FastMCP::new("docs")
        .skill(Skill::from_directory(dir)?)
        .run()
        .await
}
```

A program that runs away from its source tree, such as a release binary,
needs the directory installed beside it, or its files compiled in with
`Skill::from_files`.

## Serve it

`FastMCP::skill` serves a skill, and `FastMCP::skills` serves several:

```rust
use fastmcp::{FastMCP, client::Client, skills::Skill};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let triage = Skill::new(
        "issue-triage",
        "Label and route new issues.",
        "# Issue triage\n\nRead the issue, then pick labels from labels.md.\n",
    )?
    .file("labels.md", "- bug\n- feature\n")?;
    let client = Client::connect(&FastMCP::new("tracker").skill(triage)).await?;

    let resources = client.list_resources().await?;

    let uris: Vec<&str> = resources.iter().map(|r| r.uri.as_str()).collect();
    assert_eq!(
        uris,
        [
            "skill://issue-triage/SKILL.md",
            "skill://issue-triage/_manifest",
            "skill://issue-triage/labels.md",
        ]
    );
    client.close().await?;
    Ok(())
}
```

A server advertises the skills extension only when it serves at least one
skill. Serving a skill under a name that is already served replaces the
earlier skill, files and all, and the server logs a warning with
`tracing`.

## What clients see

Each file of the skill is a resource at `skill://<name>/<path>`, listed in
`resources/list` with the server's own resources, every resource in URI
order. Both parts of the URI
are percent-encoded as Python's `urllib.parse.quote(x, safe="/")` does, so
a file named `a+b.md` in the skill `review` is at `skill://review/a%2Bb.md`.

A file is sent as text when its MIME type is `text/*` and its bytes are
valid UTF-8, and as a base64 blob otherwise. The MIME type comes from the
file's extension, as in Python's `mimetypes` table, with `.md` as
`text/markdown`; an unknown extension is `application/octet-stream`.

The server also serves `skill://<name>/_manifest`, a JSON listing of the
skill's files in the form Python FastMCP's client reads.

Your own resources may use the `skill://` scheme too. A read goes to a
skill only when a skill serves that exact URI, and to your resources
otherwise. A resource registered at a URI a skill serves is never read and
is left out of `resources/list`, and the server logs a warning about it
when it starts, as the Python and Go ports warn about the duplicate.

A client that speaks the skills extension calls two methods:

- `skills/list` returns an entry for every skill, sorted by the URI of its
  `SKILL.md`, as Python FastMCP sorts them.
- `skills/get` returns the entry for one skill, by the URI of its `SKILL.md`.

An entry lists the skill's frontmatter and, for each file, its URI, size in
bytes, and SHA-256 digest, so a client can check what it reads:

```json
{
  "uri": "skill://review/SKILL.md",
  "frontmatter": {
    "name": "review",
    "description": "Review a pull request."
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

## Read skills with the client

The [client](client.md) has a method for each step. `client.list_skills()`
returns every entry, following `skills/list` from page to page, and
`client.get_skill(uri)` returns one. `client.read_skill(uri)` reads every
file of a skill and returns it as a `Skill`:

```rust
use fastmcp::{FastMCP, client::Client, skills::Skill};

fn release_notes() -> Result<Skill, fastmcp::skills::SkillError> {
    Skill::new(
        "release-notes",
        "Write release notes from merged pull requests.",
        "# Release notes\n\nGroup changes by theme.\n",
    )?
    .file("template.md", "## Highlights\n")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("writer").skill(release_notes()?)).await?;

    let entries = client.list_skills().await?;
    assert_eq!(entries[0].uri, "skill://release-notes/SKILL.md");
    assert_eq!(
        entries[0].frontmatter.description,
        "Write release notes from merged pull requests."
    );

    let skill = client.read_skill(&entries[0].uri).await?;
    assert_eq!(skill, release_notes()?);
    client.close().await?;
    Ok(())
}
```

`read_skill` checks the entry before it reads any file: it must be for the
URI you asked for, list no file outside the skill or twice, and stay within
512 files and 16 MiB. It then checks each file it reads against the size and
digest in the entry, and fails with `ClientError::Skill` on the first one
that does not match. A server that does not advertise the skills extension
answers these methods with a method-not-found error, which the client
returns as `ClientError::Protocol`.

To install a skill that a client read, `Skill::write_dir` writes it to a
new directory named for the skill inside a parent you choose, creating the
parent if it is missing, and returns the directory, which
`Skill::from_directory` reads back. It never writes over a directory that
exists, and when a file cannot be written it removes the directory it made:

```rust
use fastmcp::skills::Skill;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let review = Skill::new("review", "Review a pull request.", "Read the diff first.\n")?
        .file("checklist.md", "- Tests pass\n")?;

    let root = tempfile::tempdir()?;
    let dir = review.write_dir(root.path().join("skills"))?;

    assert_eq!(dir, root.path().join("skills").join("review"));
    assert_eq!(Skill::from_directory(&dir)?, review);
    assert!(review.write_dir(root.path().join("skills")).is_err());
    Ok(())
}
```

## Read Rust skills from Python

Python FastMCP's client sends `skills/list` and `skills/get` only when it
opts into the skills extension. Without it, `list_skills`, `get_skill`, and
`read_skill` raise
`RuntimeError: This client did not opt into the Skills extension`. Pass
`SkillsClientExtension` when you build the client:

```python
import asyncio

from fastmcp import Client
from fastmcp.skills import SkillsClientExtension


async def main() -> None:
    async with Client("http://127.0.0.1:8000/mcp", extensions=[SkillsClientExtension()]) as client:
        for entry in await client.list_skills():
            print(entry.uri)


asyncio.run(main())
```

The `fastmcp list --skills` command opts in for you. The repository's
interop tests read skills both ways between this crate and Python FastMCP
4.2.8; `just interop` runs them.

## Differences from Python

Python FastMCP reads frontmatter as YAML 1.1, where a plain `yes`, `no`,
`on`, or `off` is a boolean, so it rejects `name: yes`. fastmcp-rs reads
YAML 1.2, where those are strings, so it accepts that name. Quote such
values in frontmatter that both languages read. `Skill::new` already quotes
them when it writes a `SKILL.md`.
