---
title: Auth checks
description: Decide which tools, resources, and prompts each caller can see and use, by scope, role, tag, or a check of your own.
---

[Authorization](auth.md) decides whether a request gets in at all: a
provider verifies its bearer token. Auth checks decide what a caller who
got in may see and use. A check reads the verified token and the component
and returns whether to allow it. A component the checks deny is left out of
the lists, and a request that names it is refused.

There are two places to put checks, as in Python FastMCP: on one component
with `fastmcp.Authorize`, and on every component with
`fastmcp.NewAuthMiddleware`. A request must pass both.

## Checks on a component

`fastmcp.Authorize` gives a tool, resource, resource template, or prompt
checks that a request must all pass, as Python's `auth=` parameter does.
`fastmcp.RequireScopes` allows a token that holds every scope it names:

```go
s := fastmcp.New("notes", fastmcp.WithAuth(staffTokens()))
fastmcp.AddTool(s, "search_notes", searchNotesTool)
fastmcp.AddTool(s, "purge_notes", purgeNotesTool,
	fastmcp.Authorize(fastmcp.RequireScopes("notes:admin")))
web := httptest.NewServer(s.Handler())
defer web.Close()

ctx := context.Background()
for _, token := range []string{"reader-token", "admin-token"} {
	c := dialAs(web.URL, token)
	fmt.Println(token, visibleTools(ctx, c))
	_ = c.Close()
}
// Output:
// reader-token [search_notes]
// admin-token [purge_notes search_notes]
```

A caller that fails a component's checks sees the server as if the
component were not registered. The lists leave it out, `LookupTool` and its
siblings do not find it, and a call, read, or get answers with the same
error as for a name or URI the server does not serve. A completion of its
arguments is refused as an unknown reference. A skill with a file at a URI
the caller may not read is left out of `skills/list`, `skills/get`, and
`resources/directory/read`. The component's name never appears in an
error, so a caller cannot learn that it exists. A caller may subscribe to
its URI, as to any URI, but `NotifyResourceUpdated` does not tell that
caller when it changes. A client listening for list changes hears of one
only when a list it may see changed, so adding, removing, or replacing a
hidden component does not reach it.

A read tries the server's own fixed resource at the URI, then its own
templates in the order they were added, then resources added through
`MCP()`, and then the providers. A hidden fixed resource or template is
skipped, and the next of the server's own that the caller may see and
that matches the URI answers, as if the hidden one were not registered.
When none of them matches but a hidden one does, the read answers
"resource not found" and goes no further: no resource added through
`MCP()`, provider, or mounted server answers a URI that the hidden
component would have answered, and the resource list leaves out the fixed
resources at such URIs. A provider's component with the same name as a
hidden tool or prompt does not stand in for it either. Once the server's
own component is removed, its checks no longer apply.

A mounted server's components keep their own checks when the parent
serves them, and the parent's `AuthMiddleware` applies to them as to its
own, in lists, calls, reads, gets, skills, and the in-process calls such
as `fastmcp.ListTools` and `fastmcp.ReadResource`. The rule above, that a
hidden component's URIs answer "resource not found", holds inside the
server that registered the component; to the parent, a mounted server's
hidden component is one it does not serve, so the parent's later
providers may answer its URIs, and the parent lists what they serve
there.

An `AuthOption` is a value, so one can guard several components:

```go
adminOnly := fastmcp.Authorize(fastmcp.RequireScopes("notes:admin"))

s := fastmcp.New("notes")
fastmcp.AddTool(s, "purge_notes", purgeNotesTool, adminOnly)
fastmcp.AddResource(s, "notes://audit-log", func(context.Context) (string, error) {
	return "", nil
}, adminOnly)
```

## Checks on every component

`fastmcp.NewAuthMiddleware` returns middleware that applies its checks to
every component, as Python's `AuthMiddleware` does. `fastmcp.RestrictTag`
applies its scopes only to components with a tag, so the rest stay open:

```go
s := fastmcp.New("notes", fastmcp.WithAuth(staffTokens()),
	fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(
		fastmcp.RestrictTag("admin", "notes:admin"),
	)))
fastmcp.AddTool(s, "search_notes", searchNotesTool)
fastmcp.AddTool(s, "purge_notes", purgeNotesTool, fastmcp.Tags("admin"))
web := httptest.NewServer(s.Handler())
defer web.Close()

ctx := context.Background()
c := dialAs(web.URL, "reader-token")
defer func() { _ = c.Close() }()
fmt.Println(visibleTools(ctx, c))
_, err := c.CallTool(ctx, "purge_notes", nil)
fmt.Println(err)
// Output:
// [search_notes]
// Authorization failed for tool 'purge_notes': insufficient scope (required: notes:admin)
```

The middleware filters every list, and refuses a call, read, or get of a
component its checks deny. Its refusal is an `*fastmcp.AuthorizationError`
that the client sees even on a server built with `WithMaskErrorDetails`: a
tool error on `tools/call`, and a JSON-RPC error on `resources/read` and
`prompts/get`.

When the token lacks scopes and every other check allowed, the refusal is
an `*fastmcp.InsufficientScopeError` that names the scopes the token
lacks, so the client knows what to ask the authorization server for. It
also names the scopes of the `AuthMiddleware` layers after it in the
chain, up to the first layer with a check that is not about scopes, so one
re-authorization covers them all:

```go
// Every tool needs notes:read, and a tool tagged admin needs
// notes:admin as well.
s := fastmcp.New("notes", fastmcp.WithMiddleware(
	fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("notes:read")),
	fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "notes:admin")),
))
```

```go
// One refusal names the scopes of both layers, so the client asks
// for them in one re-authorization.
ctx := context.Background()
c := dialAs(web.URL, "no-scopes")
defer func() { _ = c.Close() }()
_, err := c.CallTool(ctx, "purge_notes", nil)
fmt.Println(err)
// Output:
// Authorization failed for tool 'purge_notes': insufficient scope (required: notes:admin, notes:read)
```

A refusal for any other reason, and a request for a name or URI that
nothing serves, reads "not found or not authorized" and names no scope:

```go
c := inMemory(adminServer())
defer func() { _ = c.Close() }()

_, err := c.CallTool(context.Background(), "purge_notes", nil)
fmt.Println(err)
// Output: Authorization failed for tool 'purge_notes': not found or not authorized
```

A scope refusal does tell the caller that the component exists, which is
what lets it ask for the scopes. Put checks on the component with
`Authorize` when a caller must not learn that.

A read can be answered by the server's own fixed resource at the URI, by a
template that matches it, or by a provider. Unless the server's own fixed
resource answers, the middleware checks every component that could: the
resource listed at the URI and every listed template that matches it.

## Tools that middleware injects

Middleware that serves tools of its own, as Python's
`ToolInjectionMiddleware` does, is a `fastmcp.ToolInjector`. It reports
its tools through `InjectedTool`, and checks each one with
`fastmcp.CheckToolAccess`, which applies the tool's own checks and every
`AuthMiddleware` of the server, wherever each sits in the chain:

```go
func (statusInjector) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if req.Params.Name != statusTool.Name {
		return next(ctx, req)
	}
	hidden, err := fastmcp.CheckToolAccess(ctx, statusTool, opsOnly)
	if hidden {
		return next(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("all systems normal")}}, nil
}
```

A tool its own checks hide is one the injector does not serve: it leaves
the tool out of the list and passes a call on, so the call reaches the
server's tool of that name, if it has one, which `AuthMiddleware` then
checks.

## The checks

- `fastmcp.RequireScopes(scopes...)` allows a token that holds every
  scope.
- `fastmcp.RestrictTag(tag, scopes...)` allows a component without the
  tag, and one with it only for a token that holds every scope.
- `fastmcp.RequireRoles(extract, roles...)` allows a token that holds
  every role. Roles are not part of OAuth, so `extract` reads them from
  the token's claims, as Python's `require_roles` takes a function. A
  panic in it, or a value that is not a string or a list of strings,
  means the token holds no roles.

```go
// keycloakRealmRoles reads the realm roles of a Keycloak token.
func keycloakRealmRoles(claims map[string]any) any {
	realm, _ := claims["realm_access"].(map[string]any)
	return realm["roles"]
}
```

```go
check := fastmcp.RequireRoles(keycloakRealmRoles, "editor")
```

Every check denies a request without a token, except `RestrictTag` for a
component without its tag.

A check of your own is an `AuthCheck`, or a function wrapped in
`fastmcp.AuthCheckFunc`. It gets an `AuthContext` with the verified token,
or nil without one, and the component as clients list it, such as an
`*mcp.Tool`; `AuthContext.Tags` returns the component's tags. Return an
`*fastmcp.AuthorizationError` to deny with a message the client sees:

```go
// A check that needs a verified email address, and says so.
verifiedEmail := fastmcp.AuthCheckFunc(func(_ context.Context, a fastmcp.AuthContext) (bool, error) {
	if a.Token == nil || a.Token.Claims["email_verified"] != true {
		return false, &fastmcp.AuthorizationError{Message: "verify your email address first"}
	}
	return true, nil
})
```

Any other error, and a panic, denies and is logged, and the client sees
only the refusal. `fastmcp.RunAuthChecks` runs checks the way the server
does, for code of your own that must decide the same way.

## Transports

Over stdio every check passes, as in Python: the spec gives stdio no
bearer token, and the process at the other end is local. In memory, and
over HTTP without a provider, there is no token, so a check that needs
one denies.

## Caching

`WithCache` sets one cache scope on every list and read. With checks, two
callers can get different answers to the same list or read, so a
`"public"` scope tells shared caches to serve one caller's answer to
another, which shows a caller the components hidden from it. Use
`"private"` on a server with checks.

## Request state

Request state that the server seals for a multi-round request is bound to
the caller who started it: the token's client ID, issuer, and subject, as
the Python SDK binds it. A retry with another caller's token, or with a
token where the first round had none, is refused as "Invalid or expired
requestState". See [Elicitation](elicitation.md#sealed-request-state).

## Where Go and Python differ

- An `InsufficientScopeError` is a refusal of one request inside a 200
  response, as in Python. Only the provider's required scopes answer 403
  with a `WWW-Authenticate` challenge; see [Authorization](auth.md).
- A refusal for a reason other than scopes reads "not found or not
  authorized". Python says "insufficient permissions", which tells the
  caller that the component exists.
- `AuthMiddleware` checks every component that could answer a read, not
  only the one Python's lookup finds first, because Go's reads try the
  server's templates before a provider's fixed resource.
- A skill is hidden when the caller may not read its manifest, as well as
  any of its files.
- A resource-updated notification reaches only the subscribers that may
  read the resource. Python FastMCP does not check subscriptions.
- The server sends a list-changed notification itself when a component is
  added or removed, but only to listeners whose lists changed: before
  sending one, it lists as each listener, through the middleware, and
  compares the answer with the one it last heard of. A component in the
  list that was registered again counts as a change, even when it lists
  the same, except one of a mounted server's. Python sends none
  for an added or removed component. `NotifyToolsChanged` and its
  siblings reach every listener, as Python's `notify_tools_changed` does,
  on the server they are called on and on every server it is mounted on,
  so a caller that may see nothing that changed still learns that
  something did.
- Python pins the version a list showed for a versioned component. Go has
  no component versions yet.
