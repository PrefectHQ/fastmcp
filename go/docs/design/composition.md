# Composition: mount, namespaces, and provider checks

This note describes how `Server.Mount`, `Namespace`, provider tool checks,
and `WithOnDuplicate` work, for maintainers. The user guide is
`docs/extending.md`. It builds on `foundation.md` and `middleware.md`.

## A mounted server is a provider

`Mount(child, opts...)` adds a `mountedServer` provider
(`provider_mount.go`) with `AddProvider`, so lists, calls, and their order
are the foundation's: the parent's own components, then providers in the
order they were added, first key wins. `WithNamespace` and
`WithToolNames` wrap the provider (`providerConfig.wrap`), so
`AddProvider` takes the same options. There is no `LocalProvider` type: a
server's own registry is go-sdk's, and a `*Server` mounted without a
namespace is what Python's `LocalProvider` gives a parent.

A request for a mounted component runs:

1. the parent's `dispatch` and middleware chain (`serveChain`);
2. the parent's routing, which asks the `mountedServer`;
3. `child.serveChain`, the child's middleware, with a terminal that runs
   `child.route` and then `child.sdk`, the go-sdk handler that `dispatch`
   received when the child was built;
4. the child's handler.

go-sdk's handlers read the server from `req.Session`, so the request the
child sees carries a `ServerSession` of the child: `mountSession` connects
the child once over in-memory transports and closes the client end. The
session's state records the server's protocol version without an
initialize, so go-sdk's multi-round-trip middleware in the child passes a
result that asks for input up to the parent's client instead of asking
the mount session's absent client. The request keeps the client's
`RequestExtra`: headers, token, and the `_meta` capabilities a handler
reads.

Errors translate once, at the parent's boundary. `maskForParent` applies
the child's `WithMaskErrorDetails` before the error leaves the child, and
keeps a component failure a `failure`, so the parent's boundary still
makes a tool error of it. A child that does not mask leaves masking to the
parent. The outermost mount records the client's call (`withClientCall`,
from the parent's chain state), and `maskForParent` wraps a failure of
that call in one that carries the client's name, so a masked message
names `ch_gr_tool` or `data://ch/gr/r`, not the name inside the child.
The handler's own binding keeps the child's name, because request state
is sealed with it.

`mountedServer` reports `served == false` when the child answers with
go-sdk's own unknown-tool, "Resource not found", or unknown-prompt error,
so resolution moves on to the next provider exactly as for the parent's
own registry.

## Changes, lifespan, skills, and loops

`AddProvider` calls `forwardChanges`, which registers a synchronous
listener on the child's `changeBus` (`relay`) that publishes into the
parent's, once per parent. A change to a server three levels down reaches
every server above it. Each forward counts a hop, and a change past
`maxForwardHops` (64) is dropped with an error log, so a loop made some
way the loop check cannot see ends instead of overflowing the stack.
`NotifyResourceUpdated` is per resource and is not forwarded, as in
Python.

A server's lifespan has holders: its own `Start`, and each parent whose
`Start` started it (`holdForParent`). The parts start with the first
holder and stop when the last one lets go (`releaseForParent`, or the
server's own `Shutdown`), so a child served on its own and mounted on a
gateway keeps its providers running when the gateway shuts down. The
counts live under the life lock, beside `started`.

`mountedServer` is a `SkillSource`. Its `Skills` runs a `skills/list`
request through the child's middleware chain, with a terminal that lists
the child's whole catalog, and keeps the skills whose entries the chain
returns, so a child's middleware that refuses or filters `skills/list`
decides what the parent's skills methods see. `Namespace.Provider` keeps a
`SkillSource` one, prefixing each path with the namespace. The parent's
`claimedSkills` leaves out a later skill whose path lies inside or around
an earlier one's, so a namespace that matches a skill's name cannot nest
one skill in another. When the child has the skills extension at mount
time, `Mount` registers it on the parent with `installSkillsExtension`,
which panics once the parent is serving.

`AddProvider` panics when the provider serves the parent, directly or
through mounts (`serves`, a breadth-first walk of `servedServers`). The
package-level `composing` mutex is held from that check to the provider's
registration and change forwarding, so two servers mounted on each other
from two goroutines cannot both pass it. A lock per server would not do,
because the check reads every server below the one being added to.

## Namespaces

`Namespace.Name` is `ns_name`; `Namespace.URI` inserts `ns/` after
`scheme://` (`^([^:]+://)(.*)$`, as Python), and leaves a URI without
`://` alone, which reverses to itself. Resource links in tool results and
prompt messages, and the URI of the contents a read returns when it is
the requested one, are rewritten into the namespace.

## Provider tool checks

go-sdk checks `Mcp-Param-*` headers (SEP-2243) at its HTTP transport and
input schemas in its tool handlers, both only for tools in its own
registry. `callTool` (`dispatch.go`) runs `checkProviderCall`
(`provider_validate.go`) before it calls a provider that lists the tool:
`checkParamHeaders` (`provider_headers.go`, a port of go-sdk's rules)
returns `mcp.CodeHeaderMismatch` (-32020), and the resolved input schema
refuses bad arguments with a tool error. A mounted server finds the tool
with `lookupTool`, which asks the child's go-sdk registry and then each of
the child's providers the same way, recursing into mounted grandchildren,
so the check runs no middleware at any depth and shows none a tools/list
the client never sent. A per-request cache (`toolLookups`, keyed by server,
provider index, and name) means the child's own routing does not ask its
providers again for the same call.

### HTTP status for a provider header mismatch

go-sdk answers its own header mismatch with HTTP 400; a handler that
returns -32020 goes out with HTTP 200. `handler.go` belongs to the HTTP
work, so the check records the status it wants in a slot the endpoint
puts in the request context:

- `withStatusSlot(ctx) (context.Context, *statusSlot)` adds a slot;
- `refuseWithStatus(ctx, status, err) error` records `status` in the slot,
  when there is one, and returns `err`;
- `(*statusSlot).get() int` returns the recorded status, or 0.

The endpoint wraps each POST's context with `withStatusSlot` before
go-sdk handles it, and when `get()` returns 400, writes the JSON-RPC
error response with status 400 instead of 200. Until then, the error
reaches the client with -32020 on every transport.

## Duplicate names

Each `Add*` holds the server's `adding` mutex from `admit` to
`register`, so two concurrent adds of one key cannot both pass.
`admit(kind, key)` (`duplicate.go`) runs before any `Add*` changes
anything: it panics for `DuplicateError` and returns false for
`DuplicateIgnore` when the key is taken; `register` logs the warning for
`DuplicateWarn`. Lists are sorted by key, so a replacement appears where
the replaced component did. Resource templates keep their registration
order for matching; a replaced template takes the old one's place in it.
