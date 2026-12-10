---
title: Running
description: Build a server with its options, then serve it over stdio or Streamable HTTP, on its own or inside your own axum application.
---

A server is only useful once a client can reach it. Desktop hosts usually
start a server as a subprocess and talk to it over standard input and
output. Remote and shared servers listen on HTTP. fastmcp-rs serves both
from the same `FastMCP` value, and lets the environment pick between them,
so one binary works in both places.

## The server object

`FastMCP::new` returns a server with a name and no components. The name is
what clients see in the `server/discover` result, and the server binds the
request state it seals to that name (see [Request state](#request-state)).
Builder methods configure the rest, and each one takes and returns the
server by value:

| Method | What it sets |
| --- | --- |
| `instructions` | Text that tells a model how to use the server. |
| `version` | The version clients see. The default is the fastmcp-rs version. |
| `state` | A value that handlers read with a `State<T>` parameter; see [Tools](tools.md). |
| `mask_error_details` | Hides the text of unexpected tool errors from clients; see [Tools](tools.md). |
| `list_page_size` | The most items in one page of a list result. |
| `cache` | The cache lifetime and scope that results advertise. |
| `request_state_key`, `request_state_keys`, `request_state_ttl` | How request state is sealed; see [Request state](#request-state). |
| `tool`, `tools`, `resource`, `resources`, `prompt`, `prompts`, `skill`, `skills` | The components. |

A component registered under a name that is already taken replaces the
earlier one, and the server logs a warning through `tracing`.

Put the construction in one function, often called `server`, so that `main`
serves the same server that your tests connect to in memory:

```rust
use fastmcp::{FastMCP, client::Client, tool, tools};
use serde_json::json;

/// Book a meeting room.
#[tool]
fn book_room(
    /// The room to book.
    room: String,
    /// How long, in hours.
    hours: Option<u32>,
) -> String {
    format!("booked {room} for {} hours", hours.unwrap_or(1))
}

fn server() -> FastMCP {
    FastMCP::new("bookings")
        .version("1.4.0")
        .instructions("Check availability before you book a room.")
        .tools(tools![book_room])
}

#[tokio::main]
async fn main() {
    let client = Client::connect(&server()).await.unwrap();

    let info = client.server_info().unwrap();
    assert_eq!((info.name.as_str(), info.version.as_str()), ("bookings", "1.4.0"));
    assert_eq!(client.instructions(), Some("Check availability before you book a room."));

    let result = client.call_tool("book_room", json!({ "room": "Ada" })).await.unwrap();
    assert_eq!(result.text(), Some("booked Ada for 1 hours"));
    client.close().await.unwrap();
}
```

`Client::connect(&server)` serves a copy of the server in memory, which is
what [Testing](testing.md) uses. The server is frozen when it starts to
serve: changing the `FastMCP` value afterwards does not change a server
that is already serving.

### Checks before serving

Every way of serving checks the server first. When a tool, resource, or
prompt takes a `State<T>` parameter and no `T` was registered with
`state`, serving fails before any request with `Error::MissingState`,
which names the component and the type. A request-state key shorter than
32 bytes fails the same way with `Error::RequestStateKey`.

### The server's own log

fastmcp-rs reports its own events through the
[`tracing`](https://docs.rs/tracing) crate: a component replacing another
of the same name, the address HTTP listens on, and a warning when the Host
and Origin checks are off or request state is sealed with a random key. It
installs no subscriber, so these events go nowhere until your program
installs one. To send log messages to the client instead, use the
`Context` log methods in a handler; see [Context](context.md).

When the server runs over stdio, standard output carries the protocol, so
nothing else may write to it. Point the subscriber at standard error.
fastmcp-rs serves through [rmcp](https://docs.rs/rmcp), which logs three
lines at `info` for every request and one at `warn` for every JSON-RPC
error reply, such as an unknown resource, so filter its target down to
errors. With the `tracing-subscriber` crate and its `env-filter` feature,
that is
`tracing_subscriber::fmt().with_writer(std::io::stderr).with_env_filter("info,rmcp=error").init()`.
To let `RUST_LOG` override the filter, pass
`EnvFilter::try_from_default_env().unwrap_or_else(|_| "info,rmcp=error".into())`
instead of the string. Set `rmcp=warn` to see each error reply.

## Serving with run

`run` serves the transport that the environment selects, and stdio when
nothing is set. This is the whole `main` of a server:

```rust no_run
use fastmcp::{FastMCP, tool, tools};

/// Book a meeting room.
#[tool]
fn book_room(room: String) -> String {
    format!("booked {room}")
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    FastMCP::new("bookings").tools(tools![book_room]).run().await
}
```

Over stdio, `run` returns `Ok(())` when the client closes standard input,
even when no request came first. Over HTTP, it serves until the process
receives Ctrl-C (SIGINT) or, on Unix, SIGTERM, then shuts down as
[Shutting down](#shutting-down) describes and returns `Ok(())`. These environment
variables select and configure the transport, and an empty variable counts
as unset:

| Variable | Meaning | Default |
| --- | --- | --- |
| `FASTMCP_TRANSPORT` | `stdio`, `http`, or `streamable-http` | `stdio` |
| `FASTMCP_HOST` | The address HTTP binds | `127.0.0.1` |
| `FASTMCP_PORT` | The port HTTP binds | `8000` |
| `FASTMCP_STREAMABLE_HTTP_PATH` | The MCP endpoint, starting with `/` | `/mcp` |
| `FASTMCP_HTTP_ALLOWED_HOSTS` | A JSON array of `Host` values to allow besides the loopback names | none |
| `FASTMCP_HTTP_ALLOWED_ORIGINS` | A JSON array of browser origins to allow besides the server's own | none |
| `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION` | `true`, `false`, or `auto`, to force the Host and Origin checks on, off, or to what the bind and lists call for | `auto`: the checks that the connection and the lists call for |

So the same binary serves HTTP when you start it like this:

```sh
FASTMCP_TRANSPORT=http FASTMCP_PORT=9000 ./bookings
```

A value that cannot be read makes `run` return `Error::Settings` before it
serves anything. `Settings::from_env` reads the same variables, and
`Settings::from_lookup` reads them through a function you pass, which is
how this example tries a value without changing the process environment:

```rust
use fastmcp::transport::{Settings, Transport};

fn main() {
    let http = Settings::from_lookup(|name| match name {
        "FASTMCP_TRANSPORT" => Some("http".to_owned()),
        _ => None,
    })
    .unwrap();
    assert_eq!(http.transport, Transport::Http);

    let error = Settings::from_lookup(|name| match name {
        "FASTMCP_TRANSPORT" => Some("sse".to_owned()),
        _ => None,
    })
    .unwrap_err();
    assert_eq!(error.variable(), "FASTMCP_TRANSPORT");
    assert_eq!(
        error.to_string(),
        r#"FASTMCP_TRANSPORT is "sse", but it must be stdio, http, or streamable-http"#
    );
}
```

`run` needs the `http-server` feature, which is on by default. Without it,
call `run_stdio`.

## HTTP

`run_http` binds an address and serves stateless Streamable HTTP at the
endpoint path, answering 404 Not Found on every other path. Each request
stands alone, with no session to keep, so any replica can answer any
request. `HttpConfig` holds the address and the checks, and its default is
`127.0.0.1:8000` at `/mcp`:

```rust no_run
use fastmcp::{FastMCP, transport::HttpConfig};

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    let config = HttpConfig::default().host("0.0.0.0").port(9000).path("/api/mcp");
    FastMCP::new("bookings").run_http(config).await
}
```

The default address is the loopback interface, so a server you start on
your laptop is not reachable from the network. Bind `0.0.0.0` to listen on
every interface, for example in a container.

### Host and Origin checks

A web page in a browser can send requests to a server on your machine. Two
checks stop that, and they follow the Python FastMCP's rules. The server
refuses a request whose `Host` header it does not allow, which is what a
DNS rebinding attack sends, with 421 Misdirected Request. It refuses a
browser request from an origin it does not allow with 403 Forbidden.

The `Host` check always allows the loopback names (`localhost`,
`127.0.0.1`, `::1`) and the address the server binds, unless that is
`0.0.0.0` or `::`. The `Origin` check always allows the server's own
origin, and a loopback origin when the `Host` is loopback too. A request
without an `Origin` header, which is what clients other than browsers
send, passes the `Origin` check.

What the checks look at depends on how the server is configured:

- On a loopback bind, or when `allowed_hosts` or `allowed_origins` is
  given, the checks follow the address each connection arrives on, as
  Python FastMCP's `auto` mode does. A connection that arrives on a loopback
  address gets both checks, even on a server bound to `0.0.0.0`, because
  that is where a rebinding attack from a local browser comes in. On any
  other connection `Host` is not checked unless hosts are listed.
- On a non-loopback bind with no setting at all, Python FastMCP installs no
  guard, and `Host` is not checked on any connection, so a reverse proxy on
  the same machine that forwards the public `Host` over `127.0.0.1` is
  served. fastmcp-rs logs a warning at startup. To get per-connection
  checks on such a server, list `allowed_hosts` or `allowed_origins`, call
  `host_origin_protection(true)`, or set
  `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION=auto`.
- Wherever no other `Origin` rule applies, a request that has an `Origin`
  header must have an origin whose host and port equal the request's
  `Host`, with a missing port read as the scheme's default, or it gets 403.
  A request without `Origin` passes. The MCP spec requires a server to
  validate `Origin` on every connection, so this follows the spec where
  Python FastMCP checks nothing. The scheme is not compared, because a
  proxy that ends TLS shows the server `http` for a page served over
  `https`. For the same reason, behind such a proxy, a server with
  `allowed_hosts` also needs the page's `https://` origin in
  `allowed_origins`. A proxy that rewrites `Host` to its upstream's name
  makes browser requests fail the rule, and needs `allowed_origins`.

An HTTP/2 request has no `Host` header, and the checks use the authority
of its URI instead.

`HttpConfig` changes the checks:

- `allowed_hosts` adds `Host` values to allow, and turns both checks on. A
  port in the header or the pattern is ignored, and `*` matches any run of
  characters, so `*.example.com` allows every subdomain and `*` allows any
  host. An empty list adds nothing: on a bind to every interface it allows
  only the loopback names.
- `allowed_origins` adds browser origins to allow, such as
  `https://app.example.com` or `http://localhost:*`, and turns the `Origin`
  check on. A missing port means the scheme's default. On a bind that is
  not loopback, with no `allowed_hosts`, it also stops the server's own
  origin from passing unless it is listed.
- `host_origin_protection(true)` checks `Host` and `Origin` on every
  request, whatever the bind, and `host_origin_protection(false)` turns
  both checks off. `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION=auto` asks for the
  checks a loopback bind gets.

A server reached by a public name, or called from a web application on
another origin, needs those names listed:

```rust no_run
use fastmcp::{FastMCP, transport::HttpConfig};

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    let config = HttpConfig::default()
        .host("0.0.0.0")
        .allowed_hosts(["mcp.example.com"])
        .allowed_origins(["https://app.example.com"]);
    FastMCP::new("bookings").run_http(config).await
}
```

### Shutting down

`run` over HTTP and `run_http` stop when the process receives Ctrl-C
(SIGINT) or, on Unix, SIGTERM, which is how a container runtime stops a
container. `serve_http` serves on a listener you bound yourself until a
shutdown future you pass resolves.

Either way, shutdown stops accepting connections, and the handlers of
requests in flight see cancellation through `ctx.is_cancelled()` and
`ctx.cancelled()`. Each request in flight still gets its handler's result
as a normal response, whether the handler stops early or runs to its end.
The server returns `Ok(())` once every one of those responses is sent and
the open connections have closed. A handler that ignores cancellation
therefore delays shutdown until it finishes. A client that tries to
connect after shutdown starts finds the port closed.

`serve_http` installs no signal handler, so pass a future that resolves on
the signals you want. This `main` stops on Ctrl-C and SIGTERM, as `run`
does, with tokio's `signal` feature:

```rust no_run
use fastmcp::{FastMCP, transport::HttpConfig};
use tokio::{net::TcpListener, signal};

/// Resolves on Ctrl-C, or on SIGTERM where there is one.
async fn stop_signal() {
    #[cfg(unix)]
    {
        let mut term = signal::unix::signal(signal::unix::SignalKind::terminate())
            .expect("installing a SIGTERM handler");
        tokio::select! {
            _ = signal::ctrl_c() => {}
            _ = term.recv() => {}
        }
    }
    #[cfg(not(unix))]
    drop(signal::ctrl_c().await);
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    let listener = TcpListener::bind("127.0.0.1:8000").await?;
    FastMCP::new("bookings")
        .serve_http(listener, HttpConfig::default(), stop_signal())
        .await
}
```

Binding port 0 lets the operating system pick a free port, which
`serve_http` logs as `listening on http://<address><path>`. This example
reads the address from the listener, connects a client over HTTP, and then
shuts the server down:

```rust
use fastmcp::{FastMCP, client::Client, transport::HttpConfig};
use tokio::{net::TcpListener, sync::oneshot};

#[tokio::main]
async fn main() {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let serving = tokio::spawn(async move {
        FastMCP::new("bookings")
            .serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let client = Client::connect(url.as_str()).await.unwrap();
    assert_eq!(client.server_info().unwrap().name, "bookings");
    client.close().await.unwrap();

    stop.send(()).unwrap();
    assert!(serving.await.unwrap().is_ok());
}
```

The client's URL target needs the `http-client` feature; see
[Client](client.md). `serve_http` takes the endpoint path from `config`
and the Host and Origin checks from the listener's address; it does not use
`config`'s host and port.

### Inside your own axum application

When the MCP server is one part of a larger program, mount
`http_service()` in your own router instead of calling `run_http`. It
returns an `HttpService`, a tower service that answers MCP at whatever path
you mount it on. Your program then owns the listener, TLS, middleware, and
shutdown:

```rust
use axum::{Router, routing::get};
use fastmcp::{FastMCP, client::Client};
use tokio::{net::TcpListener, sync::oneshot};

#[tokio::main]
async fn main() {
    let app = Router::new()
        .nest_service("/mcp", FastMCP::new("bookings").http_service().unwrap())
        .route("/healthz", get(|| async { "ok" }));

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        axum::serve(listener, app)
            .with_graceful_shutdown(async move { drop(stopped.await) })
            .await
    });

    let client = Client::connect(url.as_str()).await.unwrap();
    assert_eq!(client.server_info().unwrap().name, "bookings");
    client.close().await.unwrap();

    stop.send(()).unwrap();
    serving.await.unwrap().unwrap();
}
```

`http_service()` has the Host and Origin checks off, for a server behind a
proxy or inside an application that does its own checks.
`http_service_with(&config)` applies the checks that `config` gives for a
server bound to `config`'s host, and ignores its port and path:

```rust
use fastmcp::{FastMCP, transport::HttpConfig};

fn main() {
    let config = HttpConfig::default().allowed_hosts(["mcp.example.com"]);
    let service = FastMCP::new("bookings").http_service_with(&config).unwrap();
    let _app: axum::Router = axum::Router::new().nest_service("/mcp", service);
}
```

The service cannot see which address a connection arrived on by itself,
so it takes the bind from `config`'s host, and a service on `0.0.0.0`
treats every connection as non-loopback. To give it the per-connection
checks that `run_http` has, serve the router with the connection's local
address as axum connect info:

```rust
use fastmcp::{FastMCP, transport::{HttpConfig, LocalAddress}};

fn main() {
    let config = HttpConfig::default()
        .host("0.0.0.0")
        .allowed_origins(["https://app.example.com"]);
    let service = FastMCP::new("bookings").http_service_with(&config).unwrap();
    let app = axum::Router::new().nest_service("/mcp", service);
    let _make_service = app.into_make_service_with_connect_info::<LocalAddress>();
}
```

`LocalAddress` is an axum `Connected` type for `axum::serve` over a
`TcpListener`; pass the value to `axum::serve` in place of the router. With
a different server or listener, build `ConnectInfo<LocalAddress>` yourself
and add it to each request's extensions.

## Stdio

`run_stdio` serves standard input and output, and returns `Ok(())` when the
client closes standard input, even before its first request. It is what `run` does when no variable is
set, and it needs no feature. `serve_io` serves any reader and writer pair,
such as the two ends of a pipe:

```rust no_run
use fastmcp::FastMCP;

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    let server = FastMCP::new("bookings");
    server.serve_io(tokio::io::stdin(), tokio::io::stdout()).await
}
```

## Request state

A tool that asks for input, as described in [Elicitation](elicitation.md),
sends the client a sealed request state, which the client sends back with
its answers. The server seals that state with a key and binds it to the
server's name, the tool, and the call's arguments, so the client can read
it but cannot change it or replay it against another call.

The key comes from `request_state_key`, or else from the
`FASTMCP_REQUEST_STATE_KEY` environment variable, read as UTF-8 bytes; an
empty variable counts as unset, as every `FASTMCP_*` variable does.
With neither, the server makes a random key for the life of the process,
and logs a warning when it serves HTTP.

A random key is fine for one process. Behind a load balancer it is not: the
next round of a call can reach a replica that did not seal the state, and
that replica cannot open it. Give every replica the same key of at least 32
bytes. Use random bytes, such as the output of `openssl rand -hex 32`,
because a 32-character passphrase has far less entropy. A shorter key
fails at serve time with `Error::RequestStateKey`.

This example puts two replicas behind an axum handler that sends requests
to them in turn, so the second round of the call reaches the other replica:

```rust
use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};

use axum::{Router, extract::Request, response::IntoResponse};
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;
use tokio::{net::TcpListener, sync::oneshot};
use tower::ServiceExt;

#[derive(Deserialize, JsonSchema)]
struct Approval {
    approve: bool,
}

/// Refund an order after the user approves.
#[tool]
fn refund(ctx: Context) -> Result<String, ToolError> {
    match ctx.elicit::<Approval>("approve", "Refund the order?")? {
        Elicitation::Accept(Approval { approve }) => Ok(format!("refunded: {approve}")),
        _ => Ok("not refunded".to_owned()),
    }
}

/// One replica of the server.  Every replica gets the same key.
fn replica(key: &str) -> FastMCP {
    FastMCP::new("checkout")
        .request_state_key(key)
        .tools(tools![refund])
}

#[tokio::main]
async fn main() {
    let key = "in production, 32 random bytes from a secret store";
    let replicas = [
        replica(key).http_service().unwrap(),
        replica(key).http_service().unwrap(),
    ];
    let next = Arc::new(AtomicUsize::new(0));
    let balancer = Router::new().fallback(move |request: Request| {
        let replica = replicas[next.fetch_add(1, Ordering::Relaxed) % 2].clone();
        async move { replica.oneshot(request).await.into_response() }
    });

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        axum::serve(listener, balancer)
            .with_graceful_shutdown(async move { drop(stopped.await) })
            .await
    });

    let client = Client::builder()
        .on_elicitation(|_| async {
            let mut answer = ElicitResult::new(ElicitationAction::Accept);
            answer.content = Some(json!({ "approve": true }));
            answer
        })
        .connect(url.as_str())
        .await
        .unwrap();
    let result = client.call_tool("refund", json!({})).await.unwrap();
    assert_eq!(result.text(), Some("refunded: true"));
    client.close().await.unwrap();

    stop.send(()).unwrap();
    serving.await.unwrap().unwrap();
}
```

To rotate the key, pass the new key and the keys it replaces to
`request_state_keys(current, previous)`. The server seals with the current
key and opens state sealed with any of them, so calls in progress during a
rollout still complete. Remove the old key once the state it sealed has
expired.

`request_state_ttl` sets how long sealed state stays valid; the default is
10 minutes. A user who takes longer to answer gets the invalid-params error
`Invalid or expired requestState`, and the client has to start the call
again.

## Caching and pagination

`cache(ttl, scope)` sets the `ttlMs` and `cacheScope` hints that
2026-07-28 results carry on the list methods and `resources/read`. A client
may reuse such a result until the time runs out. Use
`CacheScope::Public` when every caller gets the same answer, and
`CacheScope::Private` when the answer depends on the caller. Without
`cache`, results carry a TTL of zero and a private scope, which tells
clients not to reuse them:

```rust
use std::time::Duration;

use fastmcp::{FastMCP, protocol::CacheScope};

fn main() {
    let _server = FastMCP::new("bookings").cache(Duration::from_secs(300), CacheScope::Public);
}
```

`list_page_size` sets how many items one page of a list result holds. The
fastmcp-rs client's list methods follow the cursors and return every item:

```rust
use fastmcp::{FastMCP, client::Client, tool, tools};

/// Book the Ada room.
#[tool]
fn book_ada() -> &'static str {
    "booked Ada"
}

/// Book the Grace room.
#[tool]
fn book_grace() -> &'static str {
    "booked Grace"
}

/// Book the Hedy room.
#[tool]
fn book_hedy() -> &'static str {
    "booked Hedy"
}

#[tokio::main]
async fn main() {
    let server = FastMCP::new("bookings")
        .list_page_size(2)
        .tools(tools![book_ada, book_grace, book_hedy]);
    let client = Client::connect(&server).await.unwrap();

    assert_eq!(client.list_tools().await.unwrap().len(), 3);
    client.close().await.unwrap();
}
```
