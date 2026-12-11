---
title: Auth checks
description: Decide which tools, resources, and prompts each caller can see and use, by scope, role, tag, or a check of your own.
---

# Auth checks

[Authentication](auth.md) decides whether a request gets in at all: a
provider verifies its bearer token.  Auth checks decide what a caller who
got in may see and use.  A check reads the verified token and the
component and allows or denies.

There are two places to put checks, as in Python FastMCP: on one
component with its `auth` builder method, and on every component with
`AuthMiddleware`.  A request must pass both.

## Checks on a component

`Tool::auth`, `Resource::auth`, and `Prompt::auth` give a component checks
that a request must all pass, as Python's `auth=` parameter does.
`require_scopes` allows a token that holds every scope it names.  The
`#[tool]`, `#[resource]`, and `#[prompt]` attributes take the same checks
as `auth = ...`.

```rust
use fastmcp::{
    Context, FastMCP,
    auth::require_scopes,
    client::Client,
    tools::Tool,
};
use schemars::JsonSchema;
use serde::Deserialize;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[tokio::main]
async fn main() {
    let search = Tool::new("search_notes", |_: Context, _: Empty| async { "found" });
    let purge = Tool::new("purge_notes", |_: Context, _: Empty| async { "purged" })
        .auth(require_scopes(["notes:admin"]));
    let mcp = FastMCP::new("notes").tool(search).tool(purge);

    // In memory there is no token, so the guarded tool is hidden.
    let client = Client::connect(&mcp).await.unwrap();
    let tools = client.list_tools().await.unwrap();
    let names: Vec<_> = tools.iter().map(|tool| tool.name.to_string()).collect();
    assert_eq!(names, ["search_notes"]);
    assert!(client.call_tool("purge_notes", serde_json::json!({})).await.is_err());
    client.close().await.unwrap();
}
```

The attributes take the same expression after `auth =`:

```rust
use fastmcp::{FastMCP, auth::require_scopes, client::Client, prompt, prompts, resource, resources, tool, tools};

/// Delete every note.
#[tool(auth = require_scopes(["notes:admin"]))]
fn purge_notes() -> String {
    "purged".to_owned()
}

/// The audit log.
#[resource("notes://audit", auth = require_scopes(["notes:admin"]))]
fn audit_log() -> String {
    "nothing yet".to_owned()
}

/// Review the notes.
#[prompt(auth = [require_scopes(["notes:read"]), require_scopes(["notes:admin"])])]
fn review() -> String {
    "Review the notes.".to_owned()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("notes")
        .tools(tools![purge_notes])
        .resources(resources![audit_log])
        .prompts(prompts![review]);

    // In memory there is no token, so every guarded component is hidden.
    let client = Client::connect(&mcp).await?;
    assert!(client.list_tools().await?.is_empty());
    assert!(client.list_resources().await?.is_empty());
    assert!(client.list_prompts().await?.is_empty());
    client.close().await?;
    Ok(())
}
```

A caller that fails a component's checks sees the server as if the
component were not registered.  The lists leave it out, and a call, read,
or get answers with the same error as for a name or URI the server does
not serve, so a caller cannot learn that it exists.  A read of a URI that
a hidden resource or template serves is answered by the next one the
caller may read that serves it: the fixed resource at the URI first, then
the templates in the order they were added.

`AuthChecks` converts from one check, a `Vec`, or an array, and each call
to `auth` adds to the checks the component already has:

```rust
use fastmcp::{
    Context,
    auth::{require_scopes, restrict_tag},
    prompts::{Arguments, Prompt},
};

let audit = Prompt::new("audit", |_: Context, _: Arguments| async { "Audit the notes." })
    .tags(["admin"])
    .auth([require_scopes(["notes:read"]), restrict_tag("admin", ["notes:admin"])]);
```

Code that runs inside a request sees the server as the request's caller
does.  `ServerHandle::get_tool`, `get_prompt`, `get_resource`, and
`get_resource_template` find a component only when the caller passes its
own checks, as Python's `get_tool` does with the current token.
`ServerHandle::call_tool` runs a tool only when the caller passes the
tool's checks and every `AuthMiddleware`'s, checked on the tool it runs,
so a tool registered or replaced while a call is under way cannot run for
a caller it denies.  Outside any request, as in a task that a handler
spawned with `tokio::spawn`, nothing knows the caller, so the lookups find
every component and `call_tool` runs any tool.

A completion whose reference names a prompt or template that its own
checks hide is refused as one that names nothing the server has: with
invalid params (-32602), "unknown prompt" or "unknown resource
template", and no completer runs.  A template is named by its URI
template or by a URI it serves.  Python answers both cases with no
values; either way the caller cannot tell a hidden component from an
absent one.

The `io.modelcontextprotocol/ui` extension in the server's capabilities
counts only the components that have no checks, since every caller gets
the same capabilities.

Notifications are filtered by caller.  A client listening for list
changes hears that a tool, resource, template, or prompt was added,
replaced, or removed only when it may see that component before or after
the change.  A subscriber hears that a resource changed only when it may
read the resource: when the fixed resource or template that answers a
read of the URI for it allows it.  A file of one of the server's own
skills is heard when every `AuthMiddleware` allows it.  Any other URI that
no registered resource or template serves, such as a skill from a skills
source, is heard by every subscriber unless an `AuthMiddleware` is on the
server; then no one hears it, because a source's skills load only for a
request.  The `notify_tools_changed` family and a change that no
component made, such as a skill's, reach every listener, as in Python.
A listener's token is the one its `subscriptions/listen` request carried.

Over HTTP, the server checks a call's `Mcp-Param-*` headers against its
arguments only for a caller who may see the tool, so a mismatched header
cannot tell a caller that a hidden tool exists.  A caller who may not see
the tool gets the answer for an unknown tool.

## Checks on every component

`AuthMiddleware` applies its checks to every component, as Python's
`AuthMiddleware` does.  `restrict_tag` applies its scopes only to
components with a tag, so the rest stay open:

```rust
use fastmcp::{
    Context, FastMCP,
    auth::{AuthMiddleware, restrict_tag},
    tools::Tool,
};
use schemars::JsonSchema;
use serde::Deserialize;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

let mcp = FastMCP::new("notes")
    .middleware(AuthMiddleware::new(restrict_tag("admin", ["notes:admin"])))
    .tool(Tool::new("search_notes", |_: Context, _: Empty| async { "found" }))
    .tool(
        Tool::new("purge_notes", |_: Context, _: Empty| async { "purged" })
            .tags(["admin"]),
    );
```

The middleware filters every list, and refuses a call, read, or get of a
component its checks deny.  The client sees the refusal even on a server
that masks error details: as a result with `isError: true` for
`tools/call`, and as an internal error (-32603) for `resources/read` and
`prompts/get`.  A completion of a denied prompt's or template's arguments
gets the same invalid-params error as one for an unknown reference.
`skills/list`, `skills/get`, and `resources/directory/read` leave out a
skill with a file that the middleware's `check_resource_access` refuses,
so a caller sees such a skill nowhere.

A tool that `ToolInjectionMiddleware` injects passes the same checks as a
registered tool, as in Go, wherever the `AuthMiddleware` sits.  Its own
`auth` checks hide it, and the server then answers as if the injector did
not provide it.  An `AuthMiddleware` that denies it refuses its calls with
the same error as for a registered tool, and it is left out of the list
along with the registered tool it replaces.  An `AuthMiddleware` added
before the injector checks the injected tool that the call reaches; the
injector asks every `AuthMiddleware` itself, so one added after it checks
the tool too.

When the token lacks scopes and every other check allowed, the refusal is
an `InsufficientScopeError` that names the scopes the token lacks, so the
client knows what to ask the authorization server for.  It also names the
scopes of the `AuthMiddleware` layers after it, up to the first layer with
a check that is not about scopes, so one re-authorization covers them all:

```text
Authorization failed for tool 'purge_notes': insufficient scope (required: notes:admin, notes:read)
```

A refusal for any other reason, and a request for a component the caller
cannot see or the server does not serve, reads "not found or not
authorized" and names no scope:

```text
Authorization failed for tool 'purge_notes': not found or not authorized
```

A scope refusal does tell the caller that the component exists, which is
what lets it ask for the scopes.  Put checks on the component when a
caller must not learn that.

## The checks

- `require_scopes(scopes)` allows a token that holds every scope.
- `restrict_tag(tag, scopes)` allows a component without the tag, and one
  with it only for a token that holds every scope.
- `require_roles(roles, extract)` allows a token that holds every role.
  Roles are not part of OAuth, so `extract` finds them in the token's
  claims, as Python's `require_roles` takes a function.  A string claim is
  one role, and an array holds one in each string.  When `extract` returns
  `None` or panics, the token holds no roles.  It panics when `roles` is
  empty.

```rust
use fastmcp::auth::require_roles;

// Keycloak keeps realm roles under realm_access.roles.
let editors = require_roles(["editor"], |claims| claims.get("realm_access")?.get("roles"));
```

Every check denies a request without a token, except `restrict_tag` for a
component without its tag.

A check of your own is `AuthCheck::new` with a function of an
`AuthContext`: the verified token, or `None` without one, and the
component as clients list it, with its tags from `Component::tags`.
Return a `bool`, or an `AuthorizationError` to deny with a message the
client sees:

```rust
use fastmcp::auth::{AuthCheck, AuthContext, AuthorizationError};
use serde_json::Value;

let verified_email = AuthCheck::new(|ctx: &AuthContext<'_>| {
    let verified = ctx.token.and_then(|token| token.claims.get("email_verified"));
    if verified == Some(&Value::Bool(true)) {
        Ok(true)
    } else {
        Err(AuthorizationError::new("verify your email address first"))
    }
});
```

A check that panics denies, and the server logs it.  `run_auth_checks`
runs checks the way the server does, for code of your own that must
decide the same way.

## Transports

Over stdio, served by `run_stdio`, every check passes, as in Python: the
spec gives stdio no bearer token, and the process at the other end is
local.  `serve_io` serves any byte stream, such as a socket, so it does
not trust its peer: as in memory, and over HTTP without a provider, there
is no token, so a check that needs one denies.

Lists and reads now differ by caller.  With `cache(ttl, CacheScope::Public)`
a shared cache may serve one caller's list to another, so keep the
default, `CacheScope::Private`, on a server with checks.

## Request state

Request state that the server seals for a multi-round request is bound to
the caller who started it: the token's client ID, issuer, and subject.  A
retry with another caller's token, or with a token where the first round
had none, is refused as "Invalid or expired requestState".  See
[Elicitation](elicitation.md).

## Differences from Python FastMCP

- Checks are synchronous functions.  Python's may be `async`.
- A refusal for a reason other than scopes reads "not found or not
  authorized".  Python says "insufficient permissions", which tells the
  caller that the component exists.
- An `InsufficientScopeError` is a refusal of one request inside a 200
  response, as in Python.  Only the provider's required scopes answer 403
  with a `WWW-Authenticate` challenge; see [Authentication](auth.md).
- There are no component versions yet, so there is no version pinning.
- List-changed and resource-updated notifications reach only the
  listeners who may see the component that changed.  Python sends them
  to every listener.  The filter applies component checks and
  `AuthMiddleware`, not other middleware that filters lists.
- `ServerHandle::call_tool` also applies `AuthMiddleware`, and the
  lookups and `call_tool` check only inside a request; see above.
- The `io.modelcontextprotocol/ui` extension leaves out components with
  checks.  Python advertises it whatever the server holds.
