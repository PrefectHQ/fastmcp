# Proxy

A proxy serves a backend's tools, prompts, resources and resource
templates through a local FastMCP server. Enable the `proxy` feature for
`create_proxy` and `proxy::ProxyProvider`. It enables `client` too.
Add `http-client` for a URL target.

## Serve a backend

`create_proxy` takes ownership of a connected client. The proxy has its
own server identity, middleware, transport and authorization checks.

```rust
use fastmcp::{Context, FastMCP, client::Client, create_proxy, protocol::JsonObject, tools::Tool};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let forecast = Tool::new("forecast", |_: Context, _: JsonObject| async { "sunny" });
    let weather = FastMCP::new("weather").tool(forecast);
    let proxy = create_proxy(Client::connect(&weather).await?);

    let client = Client::connect(&proxy).await?;
    let result = client.call_tool("forecast", json!({})).await?;
    assert_eq!(result.text(), Some("sunny"));
    client.close().await?;
    Ok(())
}
```

For a server with its own components or several backends, add a provider
under a [namespace](composition.md). To expose the backend's skills, also
register the provider with `skill_source`. Skill paths keep their names.

```rust
use fastmcp::{FastMCP, proxy::{ProxyCommand, ProxyProvider}};
use std::{process::Command, time::Duration};

let mut command = Command::new("weather-server");
command.arg("--stdio").env("REGION", "east");
let target = ProxyCommand::new(command).start_timeout(Duration::from_secs(10));
let remote = ProxyProvider::new(target).cache_ttl(Duration::from_secs(30));
let gateway = FastMCP::new("gateway")
    .add_provider(remote.clone(), Some("weather"))
    .skill_source(remote);
```

## Programs

A `std::process::Command` works directly as a target. The first request
that needs the program starts it, so discovering the gateway does not
wait for a child process. The proxy shares that process until shutdown
and restarts it on demand if it exits. Startup times out after one minute
by default. After a failed start the next attempt is delayed by 100 ms,
doubling on each failure up to 30 seconds. Requests during that interval
fail immediately. Shutdown cancels a pending start.

The child receives the program's arguments, working directory and
explicit environment entries. On Unix it also inherits `HOME`, `LOGNAME`,
`PATH`, `SHELL`, `TERM` and `USER`. On Windows it inherits `APPDATA`,
`HOMEDRIVE`, `HOMEPATH`, `LOCALAPPDATA`, `PATH`, `PATHEXT`,
`PROCESSOR_ARCHITECTURE`, `SYSTEMDRIVE`, `SYSTEMROOT`, `TEMP`,
`USERNAME` and `USERPROFILE`. Use `env_remove` to omit an inherited key.
The proxy owns the standard streams. rmcp limits a stdio line to 16 MiB.

## HTTP

A URL string reaches a Streamable HTTP server. Use `ProxyUrl` to set
headers or disable forwarding.

```rust
# #[cfg(feature = "http-client")]
# {
use fastmcp::{create_proxy, proxy::ProxyUrl};

let target = ProxyUrl::new("https://weather.example/mcp")
    .without_forwarded_headers()
    .header("X-Team", "east");
let proxy = create_proxy(target);
# }
```

Each front request gets its own HTTP client. With `http-server`, a URL
target forwards headers from the incoming request by default. It strips
the headers excluded by `Context::http_headers`, any named by
`Connection`, and `Trailer`, `Last-Event-ID` and every `Mcp-` header.
One exception is `Authorization`, forwarded only if the front server
verified no token. A token verified for the front belongs there.
Configured headers override forwarded ones. The transport follows only
same-origin redirects and caps each JSON response, error body and SSE
event at 1 MiB. A supplied client uses its own transport settings.

## What clients see

Each explicit list reads the backend. A lookup reuses the last list of
that kind for five minutes when the caller's transport, verified token,
headers and forwarded metadata match. Set `cache_ttl(Duration::ZERO)` to
disable reuse. After connection setup, the proxy allows 30 seconds for
all pages of a list together. A list exceeding this deadline, 250 pages,
10,000 entries or 16 MiB of serialized entries fails. The gateway omits
a failed provider's list.

When a shared backend announces a change, the proxy invalidates the list
and compares its entries. The gateway checks which changed components
each listener can see. Short-lived URL connections do not subscribe.

After listing skills, the proxy allows another 30 seconds to fetch all
files and check their sizes and digests. Unchanged entries can reuse the
same caller's verified files.
The proxy considers the first 1,000 skills with a total budget of 64 MiB.
Each skill is limited to 512 files and 16 MiB.

Progress follows the request's token. Logs from shared connections have
no token, so the proxy drops ambiguous logs while requests overlap,
including background refreshes.

Input requests go back to the front client. The gateway wraps the
backend's opaque state in its own [sealed state](elicitation.md), binding
it to the caller, public name (including mount aliases) and arguments.
The backend gets its original state back intact. Error masking applies on
calls, reads and prompts.

Proxied tools run immediately. The gateway refuses background tasks for
them. The proxy does not relay completions or resource subscriptions.
