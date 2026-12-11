# Design note: composition

This note describes how providers, `mount`, `Namespace`, and
`OnDuplicate` work, for maintainers.  The user page is
[composition.md](../composition.md).  It builds on
[foundation.md](foundation.md) and [middleware.md](middleware.md), and
follows the Go port's `docs/design/composition.md`; the differences are
listed at the end.

## Providers

`fastmcp::providers` holds the `Provider` trait and its object-safe form,
`DynProvider`.  `Components::providers` is a `Providers`, an `Arc<[Entry]>`
that a request clones out of the registry lock, as the middleware stack
is.  An `Entry` holds the provider, its name for logs and start errors,
and, for a mount, the mounted server's handle for the loop check.

Each terminal function asks its providers with one call at its end
(`providers/dispatch.rs`):

| Terminal | Provider call |
| --- | --- |
| `ListTools`, `ListResources`, `ListResourceTemplates`, `ListPrompts` | `list_*(ctx, own)`: every provider lists at once (`join_all`); the merge keeps `own`, then each provider's items whose key is new, in provider order.  A failed list is logged and skipped. |
| `ServerHandle::call_tool`, when the tool is not the server's own | `call_tool(server, params, ctx)`: for each provider, `get_tool(name)` through `looked_up`, which logs a failed lookup and treats it as `None`, as Python's `AggregateProvider` does; the first that has the tool gets the call.  `Ok(None)` from the call moves on. |
| `ReadResource`, when no skill or own resource serves the URI | `read_resource(params, ctx, unserved)`: for each provider, `get_resource(uri)` and then `get_resource_template(uri)` through `looked_up`; the first that has one gets the read, and its `Ok(None)` or no such provider answers with the error the server would have sent. |
| `GetPrompt`, when the prompt is not the server's own | `render_prompt(params, ctx, unserved)`, likewise with `get_prompt(name)`. |
| `Complete`, when the reference names no prompt or template of the server's own | `found_prompt` or `found_resource` decides whether a provider serves it; the server's own completer answers. |

Because `ServerHandle::call_tool` falls through, a background task that
runs a provider's or a mounted server's tool reaches it too.  When the
call runs inside a caller's scope, `call_tool` refuses the provider's
tool as unknown if the server's `AuthMiddleware` layers deny it
(`tools::serve::layers_allow`), so an in-process call passes the same
checks as the client's own call.

## Mount

`ServerHandle::mount` adds a `Mounted` provider (`providers/mount.rs`)
wrapped in its namespace.  A request for one of the child's components
runs:

1. the parent's `dispatch` and middleware chain;
2. the parent's terminal, which asks `Mounted`;
3. `middleware::run(child, operation, child_ctx)`: the child's
   middleware, then the child's own terminal, with its own providers;
4. the child's handler.

`child_ctx` is `Context::for_server(child, request)`: the same source
(peer or snapshot), values, and cancellation as the client's request, with
the child's handle, request-state codec, and name.  The child's handlers
and middleware read the child's state and options, and seal and open
`requestState` with the child's key and the child's name for the
component, so a multi-round call through a mount works as on the child
alone.  The client's arguments are the same, so the digest matches.

The call runs in a `delegate` span with Python's `delegate_span`
attributes (`fastmcp.provider.type = "FastMCPProvider"`,
`fastmcp.component.key`, `mcp.method.name`), named
`delegate {component}`, for the telemetry bridge.

### Masking

`masked_for_parent` applies the child's `mask_error_details` when the
child sets it: an unexpected error becomes the masked text (and is logged
there) before it leaves the child, so no parent middleware, span, or
client sees what the child hides.  A message or protocol error passes as
it is.  A child that does not mask returns the error with its cause, and
the parent's own boundary masks it as the parent masks.  Errors are
settled once, at the parent's `dispatch`.  A failure of the child's
`skills/list` goes through `masked_for_parent` too.

The masked text is Python's (`Error calling tool 'name'`, `Error reading
resource 'uri'`, `Error rendering prompt 'name'`) and names the context's
component, which is the name or URI as the server that masks knows it.
A grandchild that masks names `boom` for a call of `c_g_boom`, as Python
does; Go's `withClientCall` names `c_g_boom`.

A lookup never returns an error out of a child: `Mounted`'s `get_*`
methods ask the child's providers through `looked_up` too, so a failed lookup is
logged where it happens and skipped, and no lookup error can carry a
masking child's details to the parent.

### Which mounted server serves

`Mounted::get_tool`, `get_prompt`, `get_resource`, and
`get_resource_template` read the child's registry, then ask the child's
providers, with no middleware at any depth, so a call shows no server a
list the client never sent (Go review C5).  Dispatch asks them before a
call, read, or get, so the child's middleware runs only for a component
the child serves.  When the child runs and answers with its own
unknown-name or unknown-URI error, `served` turns it into `None`: the
parent asks its next provider for a call, and for a read or a get answers
with its own unknown-name or unknown-URI error, since the provider whose
lookup found the component is the one that serves it, as in Python.

### Serving checks

`ServerHandle::check_serving` holds the checks `freeze` makes: the
environment's masking setting, missing `State<T>`, `x-mcp-header`
annotations, a builder duplicate under `OnDuplicate::Error`, the
extensions, and the request-state key.  It then checks every server
mounted below, through `Providers::served`, so a parent fails to serve
with the error its child would refuse to serve with.  `mount` on a parent
that already serves runs the child's checks and returns their error.

### Loops, changes, and lifespan

`mount` holds the static `COMPOSING` mutex from the loop check to the
relay's registration, so two servers mounted on each other from two
threads cannot both pass (Go review C2).  The check walks every server
below the child through `Entry::serves`.

`ChangeBus` holds relays: `Weak` references to the buses of the servers
that mount it, so a relay keeps no parent alive.  A mount registers the
parent's bus on the child's, once however many times the child is
mounted on that parent, with one `Through` per mount, and `relay` and
`send` drop relays whose bus is
gone, so a child mounted on many short-lived parents keeps none of
theirs.  A change three servers down reaches every server above.
`notify_resource_updated` is per resource and is not relayed, as in
Python and Go.

Each change gets an id when it is first published, and keeps it as it is
relayed.  A bus does not send again an id among the last 64 it sent, so a
diamond delivers one change to the top bus even while other changes
arrive between its two copies, where Go's subscription ORs the pending
sets to the same end, and a loop the mount check cannot see stops where
it started.

The event keeps its `touched` components, and each mount's `Through`
(`relay_through` in `providers/mount.rs`) passes them up: it records each
component's listing and the child's `AuthMiddleware` layers, then renames
it by the mount's namespace and tool names.  `Listener::hears` checks a
component's own checks on its listing at the server it is registered on,
each recorded server's layers on the listing that server lists, and the
listened server's layers on the name it lists, so a listener hears of a
child's change only when it may see one of the components, as a list it
gets would show it.  A child mounted twice on one parent relays once,
with the components as each mount names them.

The lifespan starts `lifespan_entries`: the extensions, then one
`ProviderLifespan` per provider, an extension that serves nothing and
whose `start` and `stop` call the provider's.  So a provider starts,
stops, and is cleaned up after a cancelled start exactly as an extension
is, and its start error is `Error::ExtensionStart` with the identifier
`provider {type}` or `mounted server {name}`.  `Mounted::start` calls the
child's `FastMCP::start` and keeps the `Running`; the child's lifespan is
counted, so a child also served on its own keeps running when the parent
stops (Go review C3).

## Renames and skills

`mount_with_tool_names` wraps `Mounted` in `Renamed` (`providers/renamed.rs`)
before the namespace, as Python applies its `ToolTransform` before the
namespace: a renamed tool is listed, looked up, and called under its new
name only.

When the child has skills at mount time, `mount` adds a `MountedSkills`
skill source (`providers/skills.rs`) to the parent, which registers the
parent's skills extension if it has none.  On each request it runs
`skills/list` through the child's middleware, following every page, and
keeps the skills of the child's catalog whose entries the child listed,
each at `{namespace}/{path}`.  The parent's catalog then serves their
entries, files, and directories, and its overlap rule leaves out a later
skill inside or around an earlier one, as Go's `claimedSkills` does.

## Namespace

An empty namespace is none, as Python's `namespace or ""` and `if
namespace:` make it.  `Namespace::name` is `ns_name`; `Namespace::uri` inserts `ns/` after a
non-empty scheme without `:` and its `://`, as Python's
`^([^:]+://)(.*)$`, and leaves any other URI alone.  The `Namespaced`
provider renames what its inner provider lists, maps a request's name or
URI back (returning `None` outside the namespace), and rewrites resource
links in tool and prompt results and the URI of contents read at the
requested URI.

## Completion

`completion::serve::route` looks a reference up in the server's own
registry, then through `found_prompt` or `found_resource`, and answers
with the server's own completer, as Python's `_completion_target` reaches
providers through `get_prompt` and `get_resource_template` and the
parent's handler answers.  `AuthMiddleware::on_complete` checks the
provider's component, as `permit` does the server's own.

## Mcp-Param headers

rmcp checks `Mcp-Param-*` headers in its HTTP transport, before the
request reaches the server, against `ServerHandler::get_tool`, which is
synchronous and reads `auth::caller_tool`.  A provider's lookup is
asynchronous, so `HttpService::handle` looks the tool up first
(`providers/headers.rs`): for a `tools/call` made with protocol version
2026-07-28 or later that none of the server's own tools the caller may
run serves, it asks the providers through `found_tool` with a detached
context carrying the request's headers and access token.  It runs rmcp's
handling inside the caller's task-local scope (`auth/checks/caller.rs`),
which holds the caller and that definition, and `caller_tool` falls back
to the definition.  `called_tool` drops a provider's definition that the
server's `AuthMiddleware` layers deny the caller.  So rmcp checks a
provider's tool with its own rules and answers a mismatch with HTTP 400,
as for the server's own tools, and a mounted tool that the child's own
checks or the parent's `AuthMiddleware` hide answers as an unknown one.
A tool that only the child's `AuthMiddleware` refuses is checked, since
the call answers with the child's refusal, which tells the caller the
tool exists, as Python's does.

## Auth checks

`Mounted`'s lookups use the child's own checks (`tools::serve::visible`
and the like), as Python's `FastMCPProvider` asks the child's `get_tool`,
which applies no middleware.  Lists, calls, reads, and gets run the
child's middleware and terminal, so the child's `AuthMiddleware` refuses
there with its own text, which reaches the client as Python's does.  The
parent's `AuthMiddleware` decides a call, get, or read of a component the
parent's own registry does not serve from `tools::serve::served`,
`prompts::serve::served`, and `resources::serve::served`, which fall back
to the same provider lookups dispatch uses, so the component checked is
the one served.

## Duplicates

Each registry holds a `Duplicates`: the `OnDuplicate` policy and the first
key a builder registered twice under `Error`.  `add` warns and replaces,
replaces, or keeps the first.  `try_add`, which the `ServerHandle::add_*`
methods call inside one write lock, refuses a taken key under `Error`, so
two concurrent adds of one name cannot both pass (Go review C8).  A
builder cannot return an error, so under `Error` it keeps the first
component and `freeze` fails with `Error::DuplicateComponent`.

## Differences from Go

- Go runs `Provider.ListTools` for every earlier provider on a call; here
  each provider's `get_tool` runs, whose default lists, so a provider with
  many tools should implement `get_tool`.

## Not yet

- Python's `mount` of a remote server (a proxy) is workstream 23.
- A manifest marker for mounted components (Go's `markMounted`) belongs
  to the manifest workstream; it can tell a mounted entry by
  `Entry::serves`.
