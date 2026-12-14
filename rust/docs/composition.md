# Composition

A server can serve components that are not in its own registry: another
server's, mounted on it, or a provider's, such as rows of a database or the
operations of a remote API.  This is Python FastMCP's `mount`,
`add_provider`, and `Namespace`.

## Mount a server

`FastMCP::mount(&child, namespace)` serves `child`'s tools, resources,
resource templates, and prompts through the parent.  With a namespace, a
tool or prompt named `forecast` is listed as `weather_forecast`, and a
resource at `data://today` as `data://weather/today`:

```rust
use fastmcp::{Context, FastMCP, client::Client, protocol::JsonObject, tools::Tool};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let forecast = Tool::new("forecast", |_: Context, _: JsonObject| async { "sunny" });
    let weather = FastMCP::new("weather").tool(forecast);
    let gateway = FastMCP::new("gateway").mount(&weather, Some("weather"));

    let client = Client::connect(&gateway).await?;
    let tools = client.list_tools().await?;
    let result = client.call_tool_raw("weather_forecast", json!({})).await?;
    client.close().await?;

    assert_eq!(tools[0].name, "weather_forecast");
    assert_eq!(result.content[0].as_text().unwrap().text, "sunny");
    Ok(())
}
```

Pass `None`, or an empty namespace as Python does, to serve the child's
components under their own names.  A URI without `://`, such as
`urn:example:config`, keeps its name in a namespace.
Resource links in tool results and prompt messages are rewritten into the
namespace, and so is the URI of the contents a read returns when it is the
URI the client read.

The mount is live.  A component added to the child, before or after the
parent serves, is served by the parent on the client's next list, and a
change to the child's lists reaches the parent's clients that listen for
changes.  A server can be mounted on several parents, and a mounted server
can have its own mounts.  Mounting a server on itself, directly or through
its own mounts, fails with `Error::MountLoop` from `ServerHandle::mount`,
because every request for its components would loop; the builder logs that
error and leaves the mount out.

A mounted server gets the checks it would get if it were served on its
own: a component that needs `State<T>` the child never registered, a
tool's invalid `x-mcp-header` annotation, or a duplicate the child's
builder registered under `OnDuplicate::Error` makes the parent fail to
serve with the child's error.  `ServerHandle::mount` on a parent that
already serves returns that error, and the parent does not mount the
child.

### Renaming tools

`mount_with_tool_names(&child, namespace, [("old", "new")])` serves each
tool the list maps under its new name, and not under its old one, as
Python's `mount(..., tool_names=...)` does.  The new name takes the
namespace, so `("get", "fetch")` with the namespace `api` is called as
`api_fetch`.

### What runs on a mounted component

A request for one of the child's components runs the parent's middleware,
then the child's middleware, then the child's handler.  The handler's
`Context` is the client's request, with the child's server:
`ctx.server()` is the child, and so are the `State<T>` values and the
request-state key it uses.

The child decides what its errors show.  When the child sets
`mask_error_details(true)`, an unexpected error leaves the child already
masked, so neither the parent's middleware nor the client sees its text.
When the child does not mask, the error reaches the parent's middleware
with its cause, and the parent masks it if the parent masks errors.  The
masked text names the component as the server that masks it knows it, as
Python's does: a child that masks reports `Error calling tool 'forecast'`
for a call of `weather_forecast`, and a parent that masks reports `Error
calling tool 'weather_forecast'`.

Lists run the child's list middleware, so a child that hides a tool from
its own clients hides it from the parent's.  A call, read, or get looks
the component up in the child without running any list middleware, at
any depth, as Python does.  So when a child's list middleware hides a
tool and a later provider lists a tool of the same name, the list shows
the later provider's tool and a call runs the child's.

Auth checks apply on both sides, as in Python.  The child's own checks
(a component's `auth`) and the child's `AuthMiddleware` decide what the
child lists and serves to the client, so a component that the child hides
from a caller is not listed, called, read, or gotten through the parent
either.  The parent's `AuthMiddleware` then checks each mounted component
as the parent lists it, with its namespaced name and the child's tags, so
`restrict_tag` on the parent covers mounted components too.  It checks
the component the call, read, or get would reach, found by the same
lookup, including a call that a tool makes in process with
`ServerHandle::call_tool`.  When the child's `AuthMiddleware` refuses a
request, the client gets the child's refusal, as in Python, such as
`Authorization failed for tool 'search': insufficient scope`, so the
caller learns that the component exists, as Python's caller does.  For
the same reason, over HTTP the `Mcp-Param-*` header check runs on such a
tool, while a tool that the child's own checks or the parent's
`AuthMiddleware` hide answers a mismatched header as an absent tool does.

A client that listens for list changes hears of a change to a mounted
component only when it may see that component: the child's own checks
and `AuthMiddleware` decide on the component under the child's name, and
then the parent's `AuthMiddleware` decides on it under the name the
parent lists.

The parent's completer completes a mounted prompt's or template's
arguments, as Python's parent answers with its own completion handler:
the child's completers do not run.  A reference to a mounted prompt or
template the caller may not see answers as one that does not exist, and
a parent with no completer of its own answers that it does not serve
completion.

A read runs the parent's resource options: a parent's `cache` hint
replaces the child's on every read that reaches the child, as Python's
server-wide hint does, so the parent decides how a mounted server's
per-user resources are cached.

### Skills

When the child serves skills at the time it is mounted, the parent's
skills extension serves them too: `skills/list` and `skills/get` list
them, and their files are read at `skill://{namespace}/{name}/...`.  The
parent asks the child's `skills/list`, through the child's middleware, on
each request, so a child that leaves a skill out of its own list leaves it
out of the parent's. Each request uses one catalog for the child's pages,
access checks and files. The next request can see a new catalog.

Namespaces stack. Mounting `review` under `team` and then `org` serves its
instructions at `skill://org/team/review/SKILL.md` and its supporting files
under `skill://org/team/review/`. A hidden file keeps its whole skill out
of discovery. If two mounts serve the same skill path, Rust and Go use
the first skill and its files. Python FastMCP 4.2.8 omits that skill.

### Order and names

The parent lists its own components first, then each provider's and
mounted server's in the order they were added, and keeps the first
component of each name or URI.  A call, read, or get goes to the
parent's own component, else to the first provider that serves it, which
is the component the list shows unless a mounted server's list middleware
hides one (see above).  Lists are sorted by name or URI before they are
paged.  A call of a tool that the parent has but hides from the caller
answers as an unknown tool, even when a provider serves a tool of that
name, as in Python; a get or read of a hidden own prompt or resource
goes on to the providers.

When two mount paths lead to the same server, the parent announces a
list change once. A listener hears about a changed component if it can
see the component through either path. For example, if a shared server
adds `echo` and the parent hides `left_echo`, a listener that can see
`right_echo` still receives one tool list change.

### Lifespan

A mounted server's lifespan runs while its parent's does.  Starting the
parent starts the child's extensions and providers, unless the child is
already running, and stopping the parent stops them unless something else
still holds the child, such as the child's own transport.

## Add a provider

A `Provider` serves components from anywhere.  Each method has a default
for a provider that serves nothing of that kind, so a provider implements
only what it serves:

```rust
use std::sync::Arc;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::RequestError,
    protocol::{CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, Tool},
    providers::Provider,
};
use serde_json::json;

struct Clock;

impl Provider for Clock {
    async fn list_tools(&self, _: &Context) -> Result<Vec<Tool>, RequestError> {
        let schema = json!({"type": "object"}).as_object().cloned().unwrap_or_default();
        Ok(vec![Tool::new("now", "The time.", Arc::new(schema))])
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        _: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        if params.name != "now" {
            return Ok(None);
        }
        let result = CallToolResult::success(vec![ContentBlock::text("noon")]);
        Ok(Some(result.into()))
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let server = FastMCP::new("time").add_provider(Clock, Some("clock"));

    let client = Client::connect(&server).await?;
    let result = client.call_tool_raw("clock_now", json!({})).await?;
    client.close().await?;

    assert_eq!(result.content[0].as_text().unwrap().text, "noon");
    Ok(())
}
```

A call, read, or get returns `Ok(None)` for a name or URI the provider does
not serve, and the server asks the next provider.  A list that fails is
logged and left out, so one provider that cannot list does not hide the
others.  `get_tool`, `get_prompt`, `get_resource`, and
`get_resource_template` return one component's definition; their
defaults list the components and find the one named.  The server asks
them before a call, get, or read, to find the provider that serves it,
and the server's `AuthMiddleware` checks the definition they return.  A
lookup that fails is logged and that provider is skipped, as in Python,
so a provider that is down does not make a later provider's components
unreachable.  Over HTTP, a tool's definition is
also what rmcp checks the request's `Mcp-Param-*` headers against, with
the tool's `x-mcp-header` annotations, and a mismatch is answered with
HTTP 400 and error -32020, as for the server's own tools.

`start` and `stop` open and close what the provider needs, such as a
connection.  The server starts its providers after its extensions, and
stops them before.  A provider added after the server's lifespan has
started is not started, as in Python.

There is no `LocalProvider`: a server's own registry comes before every
provider, and a server mounted with no namespace is what Python's
`LocalProvider` gives a parent.

## Duplicate names

`FastMCP::on_duplicate` decides what happens when a tool, resource,
resource template, or prompt is registered with the name or URI of one the
server has, as Python's `on_duplicate` does:

| `OnDuplicate` | What happens |
| --- | --- |
| `Warn` (default) | The new one replaces the old, with a warning in the log. |
| `Replace` | The new one replaces the old. |
| `Ignore` | The old one stays. |
| `Error` | `ServerHandle::add_tool` and the other `add_*` methods return `Error::DuplicateComponent`; a builder's duplicate makes serving fail with it. |

```rust
use fastmcp::{Context, Error, FastMCP, protocol::JsonObject, providers::OnDuplicate, tools::Tool};

fn main() {
    let tool = || Tool::new("t", |_: Context, _: JsonObject| async {});
    let server = FastMCP::new("s").on_duplicate(OnDuplicate::Error).tool(tool());

    let error = server.handle().add_tool(tool()).unwrap_err();

    assert!(matches!(error, Error::DuplicateComponent { kind: "tool", .. }));
}
```

The policy applies to components registered after it is set, and only to
the server's own registry: a provider's or a mounted server's component
with a name the server has is not listed, because the server's own comes
first.

## Differences from Python

- `ServerHandle::get_tool` and the other lookups read the server's own
  registry, not its providers.
- Python's parent passes a child's tool error through as the child
  raised it, so a parent that masks shows the details of a child that
  does not.  Here the parent masks it.
- Python's `mount` also proxies a remote server; that is not here yet.
