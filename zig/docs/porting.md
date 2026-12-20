# porting from python fastmcp

fastmcp is to `mcp` what FastMCP is to the python SDK. the line between them:
`mcp` implements what the wire says and checks both directions (it binds
handlers, validates requests and results); anything that needs a policy about
where things come from, how they are stored, or how a developer declares
them lives here. when in doubt, read what the python SDK ships for the same
feature: if it takes handlers, `mcp` takes handlers.

## here today

- tools, resources (and templates), prompts from plain methods; schemas from
  zig types at compile time (`schema_gen`)
- errors as `isError` results (`ctx.fail`), protocol errors (`ctx.reject`)
- skills: `Skill` values, `.skill_dirs`, `.load_skills`, and the
  `skills.Catalog` behind them (on `mcp.skills.extension`)
- custom extensions whose methods are typed app methods
- multi round-trip elicitation: `ctx.elicit(key, T, message)`, the form
  derived from `T`, answers carried across rounds in sealed state
- caching hints on the lists, `run()` (stdio or HTTP by argv/env),
  `testing.Harness`

## next, best first (reference: fastmcp 4.2.x, `docs/servers/`)

1. events: typed event types (`payload`/`args` structs → schemas) over
   `mcp.events.Registry`, plus an in-process ring that implements cursors,
   `maxAgeMs`/`truncated` and `hasMore` (python twin: fastmcp #6489)
2. background tasks: `.task = .optional | .required` on a tool, on
   `mcp.tasks.Manager` (`tasks.mdx`)
3. visibility and tags: per-request filtering of listings and calls, the
   basis for auth-scoped catalogs (`visibility.mdx`)
4. mounting: comptime composition of servers with namespacing
   (`composition.mdx`, `transforms/namespace.mdx`)
5. small: elicitation in resources and prompts, a typed `ctx.state(T)`,
   completions, icons, list pagination, tool timeouts, list-changed
   notifications

not planned: code mode and tool search (LLM-side catalog tricks), the
filesystem provider (python import discovery), dependency injection (methods
already receive what they ask for by type), storage backends and auth
providers until a server needs them.
