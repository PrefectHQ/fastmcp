---
name: fastmcp-server
description: Build, extend, or review MCP servers with FastMCP in Python, TypeScript, or Go, or with another language's MCP SDK, using documentation matched to the project's version.
---

# Authoring MCP servers

This skill covers what makes an MCP server good in any language. The
language-specific details live in a reference file:

| Language | Package | Reference | Documentation index |
| --- | --- | --- | --- |
| Python | `fastmcp` | [python.md](https://github.com/PrefectHQ/fastmcp/blob/main/skills/fastmcp-server/references/python.md) | https://gofastmcp.com/llms.txt |
| TypeScript | `@prefecthq/fastmcp-ts` | [typescript.md](https://github.com/PrefectHQ/fastmcp/blob/main/skills/fastmcp-server/references/typescript.md) | https://fastmcp-ts.docs.prefect.io/llms.txt |
| Go | `github.com/PrefectHQ/fastmcp/go` | [references/go.md](references/go.md) | `docs/llms.txt` in the module source |

Use the project's existing language and MCP library. A request for an MCP
server is not a reason to migrate a project to FastMCP or to another language.
For a language FastMCP doesn't cover, use that language's official MCP SDK
(listed at https://modelcontextprotocol.io/docs/sdk) and apply the rest of this
skill unchanged.

## Find the current API

Check which version the project has installed and what its dependency
constraints allow. Read the documentation index for that language and fetch
only the pages the task needs, through their `.md` URLs. When the docs and the
installed package disagree, trust the installed source and signatures. Keep the
project's constraints unless an upgrade is part of the request. For a new
project, check the current stable release before choosing a version.

## Design the interface

Pick the MCP primitive that fits what the server exposes: tools for operations,
resources for content a client reads by URI, and prompts for reusable message
templates.

Let the tasks a client will actually do decide where one tool ends and the next
begins. Prefer a typed operation such as `search_notes(query, limit)` over a
generic `execute(action, payload)`. A description should say when to call the
tool, what it changes, and what the result means. Use enums or literal types for
closed choices and describe each parameter. Then look at the schema the client
receives, because wrappers, transforms, and generated code can drop
requiredness, enum values, or nested fields.

For paginated or bounded results, say whether the answer is complete and how
to get the rest. An upstream failure is not an empty result: report it as a
tool error with enough information for the client to recover. Keep secrets and
backend internals out of error messages the client can see.

When clients need a repeatable workflow across several operations, ship a skill
with the server. Put task order and recovery steps in the skill and keep each
tool description about that tool alone. Check that the target host actually
reads and uses the skill: being listed is not the same as being used.

## Verify through a client

Connect a client to the server, in process where the library allows it, and
check a representative call, the schema and result the client sees, and a
meaningful failure. For composed or namespaced servers, check the public names
and URIs through the outer server. Run the real transport and authentication
when the change touches connection or deployment behavior. An import that
succeeds, or an agent's final message, does not show the server works.

## Evaluate agent workflows

When the task is about how agents use the server, give an agent a user-level
request against a known starting state and check the outcome against
independent evidence, such as the upstream API or database. For writes, check
both what should change and what should stay the same. Give the agent only the
capabilities its real client supports. Read the traces for missed discovery,
invalid arguments, and repeated retries before changing descriptions or tool
boundaries. Fewer tools or tokens is not the goal; task success is.
