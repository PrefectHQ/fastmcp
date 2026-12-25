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
  limits, a response size limit, response caching. not yet: tool injection
- response caching: `middleware.ResponseCache` caches what python's
  `ResponseCachingMiddleware` does, for as long. on purpose unlike python,
  which goes on answering calls of a tool after `disable` and lists without
  one just added until they expire: a change empties the cache
- `Store` is py-key-value's interface plus writes that depend on whether the
  key is there; `MemoryStore` is the only backend so far
- mounting: `.mount` (or `Server.mount`), with `.namespace`, `.tool_names` and
  `.transforms`; `Provider` and `Transform` for anything else that makes up or
  changes components. names, order, versions, errors and masking are held
  against python's answers (`src/testdata/composition.py`)
- `transforms.ToolChanges`: python's `ToolTransform` and `Tool.from_tool`,
  `forward` and `forward_raw` included
- `Registry`: python's `add_tool` and `remove_tool` and their like, with
  `on_duplicate`
- `.completion` (`@mcp.completion`), `.timeout_ms` on tools (`timeout=`, not
  for background tasks), `.routes` (`@mcp.custom_route`, with the same
  refusals and slash redirects; a redirect's `location` is a path, not a full
  URL). server cards are on the cross-SDK feature list, but python FastMCP
  has no code for them to match yet
- versions, tags and visibility: `.version`, `.tags`, `.visibility`,
  `Server.enable`, `disable`, `enableOnly`; `_meta.fastmcp` in lists
- list pagination, icons, error masking, list-changed notifications that reach
  the servers a server is mounted on
- background tasks: `.task = .optional | .required` on a tool, run by the
  server's own `mcp.tasks.Manager` (the extension slot is added only when a
  tool asks); `ctx.progress`, `ctx.elicit`, `ctx.cancelled` work inside
- field constraints (`pub const json_schema = .{ .fields = ... }` via zschema,
  pydantic's `Field(ge=, max_length=)`), enforced by the argument check; `json.ArrayHashMap(V)` results as open
  objects, like a `-> dict[str, Any]` tool
- bearer tokens without OAuth (`RunOptions.auth` with no authorization
  servers), like python's bare `TokenVerifier`
- token verification: `auth.Jwt` (`JWTVerifier`), `auth.Introspection`
  (`IntrospectionTokenVerifier`), `auth.StaticTokens`, held against python's
  verdicts on 226 recorded cases. on purpose unlike python: without an
  audience, `Jwt` accepts tokens for `auth.resource` only, where python
  accepts any with a warning (`.audience = .any` does that); a client id or
  scope that is a list or an object, and an `active` that is not a boolean,
  refuse the token. not yet: `ssrf_safe`, `MultiAuth`
- checks on who may use a component: `.auth` (`auth=` with `require_scopes`,
  `restrict_tag`, `require_roles` or a function) and `middleware.Authorize`
  (`AuthMiddleware`), held against python's answers to 1,330 recorded
  requests. unlike python: an unknown tool is a protocol error, as
  everywhere here; a role's place in the claims is given as a path, where
  python takes a function; a component whose own checks fail before a
  server's transforms is left out of lists too, where python lists it and
  then refuses the call; the in-memory test client passes every check, as
  stdio does, where python's has no token and fails them; `.cache_scope =
  .public` together with checks does not compile
- who answers when the first match is kept back or turned off, held against
  python on 168 requests: a mounted server's own stands in only for one that
  is turned off
- skills by caller: a skill is offered when the caller can read every file of
  it as its `SKILL.md` says, so checks, visibility, transforms and other
  resources at its URIs all count; those of mounted servers are offered at
  the URIs they have here. held against python on 1,650 requests. unlike
  python, `mcp` words the refusal of a URI that cannot be a skill's, and
  `resources/directory/read` exists (opt-in), showing what the caller can read
- skill files as resources: a `SKILL.md` is named and described from its
  frontmatter, as SEP-2640 asks (python names it by its path), there is no
  `_manifest` resource beside it (python keeps one for clients from before the
  extension), and text of any type is sent as text
- caching hints on the lists, `run()` (stdio or HTTP by argv/env),
  `testing.Harness`

first real port: noti-mcp (`noti/mcp-zig`), diffed on the wire against the
python server (`parity/run.sh`).

## next, best first (reference: fastmcp 4.2.x, `docs/servers/`)

1. events, the rest: an in-process ring for sources that push (python's
   `EventLog`), push and webhook delivery
2. visibility per session (`visibility.mdx`)
3. small: output schemas that mark every field required (fields are always
   sent, nulls included: python's are stricter), a model docstring as
   `description` on payload/output schemas, elicitation in resources and
   prompts, a typed `ctx.state(T)`

then, towards issue 1: auth providers, proxies, OpenAPI, telemetry, a CLI.

not planned: the filesystem provider (python import discovery), FastAPI
conversion, sampling adapters, log messages to the client (the revision
deprecates them), older protocol versions, dependency injection
(methods already receive what they ask for by type).
