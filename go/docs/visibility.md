---
title: Visibility and versions
description: Enable and disable components at runtime, register several versions of one component, and limit the versions a server serves.
---

A server can turn its components off and on while it runs, and it can
serve several versions of one component under one name. Both work as in
Python FastMCP's `enable`, `disable`, `version=`, and `VersionFilter`.

## Disabling components

`Server.Disable` takes a `fastmcp.Match` and disables the components it
selects:

```go
s := newAdminServer()
s.Disable(fastmcp.Match{Tags: []string{"admin"}})
printTools(s)
```

A disabled component is served as if it were not registered. Lists leave
it out, and a call, read, get, or completion that names it gets the error
an unknown name gets. The server sends no resource-updated notification
for it, a skill that holds it is left out, an in-process request does not
reach it, and `Server.Manifest` leaves it out. A tool call over HTTP whose
`Mcp-Param-*` headers do not match a disabled tool's arguments gets the
unknown-tool error too, not a header mismatch.

Disabling applies to every component the server serves: its own, those
added through `Server.MCP`, its providers', and mounted servers', by the
names and URIs its clients see. A mounted server's own `Disable` applies
inside it, so the parent never sees what the child disabled.

When a server mounted without a namespace serves a component with the
same key as a disabled one, kind, name or URI, and version, and that
component is not disabled, it answers in the disabled one's place, and
the lists show it, as Python FastMCP does. A plain provider's component
does not answer in its place, and neither does one with another version,
though the lists still show it. A component that auth checks hide has no
such stand-in.

`Disable` and `Enable` tell clients listening for list changes that the
lists may have changed. A client hears of it only when a list it may see
did change.

A handler can also enable and disable components for its caller alone,
with `fastmcp.EnableComponents` and `fastmcp.DisableComponents`. Those
rules apply after the server's own. See
[Sessions](sessions.md#rules-for-one-caller).

## Selecting components

A `Match` selects components by `Names` (a name, or a resource's URI, or a
template's URI template), `Keys`, `Version`, `Tags` (any one of them),
and `Components` (`"tool"`, `"resource"`, `"template"`, or `"prompt"`).
The criteria narrow each other, so this disables `reset_system` only
because it is also tagged `admin`:

```go
s := newAdminServer()
// Criteria narrow each other: this disables reset_system only if it is
// also tagged admin, which it is.
s.Disable(fastmcp.Match{Names: []string{"reset_system"}, Tags: []string{"admin"}, Components: []string{"tool"}})
printTools(s)
```

A `Match` with no criterion matches nothing, unless `All` is set. To act
on a union, call `Disable` once for each criterion.

A key is `fastmcp.ComponentKey(kind, address, version)`: the kind, the
name or URI, an `@`, and the version, which is empty for an unversioned
component. The `@` is always there, because a URI may hold one:

```go
fmt.Println(fastmcp.ComponentKey("tool", "search", ""))
fmt.Println(fastmcp.ComponentKey("tool", "search", "2.0"))
fmt.Println(fastmcp.ComponentKey("resource", "data://user@example.com", ""))
```

A key without an `@` matches nothing, and the server logs a warning for
it, as Python FastMCP warns.

## Enabling components

Rules apply in the order they were added, and the last one that matches a
component decides. `Server.Enable` overrides an earlier `Disable`:

```go
s := newAdminServer()
s.Disable(fastmcp.Match{Tags: []string{"admin"}})
// A later rule overrides an earlier one where they overlap.
s.Enable(fastmcp.Match{Names: []string{"reset_system"}})
printTools(s)
```

`Server.EnableOnly` is Python's `enable(only=True)`: it disables every
component, then enables what the `Match` selects. Later rules still apply
on top of it:

```go
s := newAdminServer()
s.EnableOnly(fastmcp.Match{Tags: []string{"public"}})
printTools(s)
```

## Versions

`fastmcp.Versioned` gives a tool, resource, template, or prompt a
version, which clients see in `_meta.fastmcp.version`. Register several
versions under one name, each with its own handler:

```go
s := fastmcp.New("search")
fastmcp.AddTool(s, "search", func(_ context.Context, a queryArg) (string, error) {
	return "v1 results for " + a.Query, nil
}, fastmcp.Versioned("1.0"))
fastmcp.AddTool(s, "search", func(_ context.Context, a queryArg) (string, error) {
	return "v2 results for " + a.Query, nil
}, fastmcp.Versioned("2.0"))
return s
```

A list shows one entry per name: the newest version the caller may use,
with every version the caller may use, newest first, in
`_meta.fastmcp.versions`. A request reaches that newest version, or the
one it names in `_meta.fastmcp.version`. A string names one version, and
an object with `eq`, `gte`, or `lt` names the newest version in a range:

```go
params := &mcp.CallToolParams{Name: "search", Arguments: queryArg{Query: "go"}}
if version != "" {
	params.Meta = mcp.Meta{"fastmcp": map[string]any{"version": version}}
}
res, err := c.Session().CallTool(ctx, params)
```

When the newest version is disabled, or its auth checks deny the caller,
lists and requests that name no version fall back to the newest version
the caller may use. A request that names a version does not fall back: it
gets the error an unknown name gets.

Versions order as `fastmcp.CompareVersions` orders them, which is Python
FastMCP's order: a leading `v` is dropped, PEP 440 versions compare as
PEP 440 does (`1.9` before `1.10`, `1.0` equal to `1`), other strings
compare as strings, and a PEP 440 version sorts before any other string.
`fastmcp.VersionSpec` matches versions the same way.

A name holds either versioned components or one unversioned component:
registering one where the other is registered panics, as Python refuses
it. `Server.RemoveTool` removes every version of a tool, and
`Server.RemoveToolVersion` removes one:

```go
s := newSearchServer()
s.RemoveToolVersion("search", "2.0")
callSearch(s, "")
```

## Version filters

`Server.AddVersionFilter` limits the versions a server serves, as Python
FastMCP's `VersionFilter` transform does. Versions outside the range are
served as if they were not registered, and requests that name no version
reach the newest version inside it:

```go
s := newSearchServer()
s.AddVersionFilter(fastmcp.VersionFilter{LT: "2.0"})
callSearch(s, "")
```

A filter lets unversioned components through unless `ExcludeUnversioned`
is set. Unlike `Disable`, a filter cannot be overridden by `Enable`.

## Differences from Python FastMCP

- Python's server-level `enable` and `disable` send no list-changed
  notification; Go's do, screened per listener, as the Go server does for
  every registration.
- Go applies visibility to the components as the server serves them, after
  its providers and mounted servers. Python's `enable` and `disable` are
  transforms in the order they were added among other transforms.
- Rules apply to the whole server. Rules for one caller, Python's
  `ctx.enable_components`, are `fastmcp.EnableComponents`,
  `fastmcp.DisableComponents`, and `fastmcp.ResetVisibility`; see
  [Sessions](sessions.md#rules-for-one-caller).
- A mounted server's resource template does not answer in place of a
  disabled template with the same key, as Python's does; only tools,
  prompts, and fixed resources have stand-ins.
