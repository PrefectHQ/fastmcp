# porting from python fastmcp

fastmcp is to `mcp` what FastMCP is to the python SDK. the line between them:
`mcp` implements what the wire says and checks both directions (it binds
handlers, validates requests and results); anything that needs a policy about
where things come from, how they are stored, or how a developer declares
them lives here. when in doubt, read what the python SDK ships for the same
feature: if it takes handlers, `mcp` takes handlers.

## here today

- tools, resources (and templates), prompts from plain methods; schemas from
  zig types at compile time (zschema)
- errors as `isError` results (`ctx.fail`), protocol errors (`ctx.reject`)
- skills: `Skill` values, `.skill_dirs`, `.load_skills`, and the
  `skills.Catalog` behind them (on `mcp.skills.extension`)
- custom extensions whose methods are typed app methods
- multi round-trip elicitation: `ctx.elicit(key, T, message)`, the form
  derived from `T`, answers carried across rounds in sealed state
- events: `.events` maps a name to a payload struct and a reader method
  (`EventPoll(T)` in, `EventBatch(T)` out); the payload's optional
  `forSubscription(event, args) ?T` gives the input schema and filters per
  subscriber, like python's `for_subscription`. poll delivery, over
  `fastmcp.events.Registry` (`src/events.zig`), which a plain `mcp.Server`
  can use too. `fastmcp.events.Client` follows a subscription from a client
- middleware: `.middleware` names fields of the app whose hooks (`onMessage`,
  `onCallTool`, ...) run around every message, with the same order and the
  same built-ins as python: timing, logging, error handling, retry, rate
  limits, a response size limit. not yet: response caching, tool injection
- background tasks: `.task = .optional | .required` on a tool, run by the
  server's own `mcp.tasks.Manager` (the extension slot is added only when a
  tool asks); `ctx.progress`, `ctx.elicit`, `ctx.cancelled` work inside
- field constraints (`pub const json_schema = .{ .fields = ... }` via zschema,
  pydantic's `Field(ge=, max_length=)`), enforced by the argument check; `json.ArrayHashMap(V)` results as open
  objects, like a `-> dict[str, Any]` tool
- bearer tokens without OAuth (`RunOptions.auth` with no authorization
  servers), like python's bare `TokenVerifier`
- caching hints on the lists, `run()` (stdio or HTTP by argv/env),
  `testing.Harness`

first real port: noti-mcp (`noti/mcp-zig`), diffed on the wire against the
python server (`parity/run.sh`).

## next, best first (reference: fastmcp 4.2.x, `docs/servers/`)

1. events, the rest: an in-process ring for sources that push (python's
   `EventLog`), push and webhook delivery
2. visibility and tags: per-request filtering of listings and calls, the
   basis for auth-scoped catalogs (`visibility.mdx`)
3. mounting: comptime composition of servers with namespacing
   (`composition.mdx`, `transforms/namespace.mdx`)
4. small: output schemas that mark every field required (fields are always
   sent, nulls included: python's are stricter), a model docstring as
   `description` on payload/output schemas, elicitation in resources and
   prompts, a typed `ctx.state(T)`, completions, icons, list pagination,
   tool timeouts, list-changed notifications

not planned: code mode and tool search (LLM-side catalog tricks), the
filesystem provider (python import discovery), dependency injection (methods
already receive what they ask for by type), storage backends and auth
providers until a server needs them.
