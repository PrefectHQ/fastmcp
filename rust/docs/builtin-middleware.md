---
title: Built-in middleware
description: Log, time, rate limit, retry, and limit the size of requests with the middleware that ships with fastmcp-sdk, the ports of Python FastMCP's own.
---

fastmcp-sdk ships the middleware that Python FastMCP ships in
`fastmcp.server.middleware`, written against the public
[middleware](middleware.md) API. Each is a type with a builder, added with
`FastMCP::middleware`, and each is behind the same names as in Python with
Rust spellings.

| Middleware | What it does |
| --- | --- |
| `LoggingMiddleware`, `StructuredLoggingMiddleware` | Log each request and notification as `key=value` text or as JSON. |
| `TimingMiddleware`, `DetailedTimingMiddleware` | Log how long each request, or each tool call, read, get, and list, takes. |
| `RateLimitingMiddleware`, `SlidingWindowRateLimitingMiddleware` | Refuse requests over a limit. They need the `rate-limit` feature. |
| `ErrorHandlingMiddleware` | Log and count errors and turn them into JSON-RPC errors. |
| `RetryMiddleware` | Run a request again after a timeout or a dropped connection. |
| `ResponseCachingMiddleware` | Replay repeatable responses for the same caller until expiry or a change. |
| `ResponseLimitingMiddleware` | Cut a tool result that is too large. |
| `ToolTimeoutMiddleware`, and `Tool::timeout` | End a tool call that runs too long. |
| `ToolInjectionMiddleware` | List and answer tools that no component provides. |
| `UsageMiddleware` | Report each tool call and prompt get to a recorder. |
| `DereferenceRefsMiddleware` | Inline the `$ref` pointers in tool schemas. |

The first middleware added runs outermost. A usual order puts the ones
that observe first and the ones that change the outcome after them:
`UsageMiddleware`, then logging and timing, then `ErrorHandlingMiddleware`,
then `RetryMiddleware`. Logging and timing then see the error as the
handler returned it and count a retried request once.

## Errors and masking

A middleware sees an error before the server masks it, and an error that a
middleware builds is not masked afterward. Every built-in that writes the
text of an error where an operator or a client can read it therefore
follows the server's `mask_error_details` itself. When the server masks,
the log line or the JSON-RPC error carries only text that the client sees
anyway (a message, a JSON-RPC error), and says "(details hidden)" for an
unexpected error. Each of them has an `error_details(true)` setting that
shows the full text regardless.

## Logging and timing

`LoggingMiddleware` logs a start message and then a success or an error
message with the duration, as `tracing` events with the target
`fastmcp::middleware`:

```text
event=request_start method=tools/call source=client
event=request_success method=tools/call source=client duration_ms=1.25
event=request_error method=tools/call source=client duration_ms=1.25 error=...
```

`StructuredLoggingMiddleware` writes the same fields as one JSON object per
message. Both can add the params to the start message
(`include_payloads`, cut to 1000 characters in the text form, as Python
does), their length, and a token estimate, and can log only some methods:

```rust
use fastmcp::{
    FastMCP,
    client::Client,
    middleware::{DetailedTimingMiddleware, LoggingMiddleware, TimingMiddleware},
};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("logged")
        .middleware(
            LoggingMiddleware::new()
                .include_payloads(true)
                .max_payload_length(Some(200))
                .methods(["tools/call", "tools/list"]),
        )
        .middleware(TimingMiddleware::new())
        .middleware(DetailedTimingMiddleware::new());
    let client = Client::connect(&mcp).await?;

    client.list_tools().await?;
    client.close().await?;
    Ok(())
}
```

`TimingMiddleware` logs `Request tools/call completed in 1.23ms` for each
request. `DetailedTimingMiddleware` names what ran: `Tool 'add' completed
in 1.23ms`, `Resource 'file:///a' failed after 1.23ms: ...`, `List tools
completed in 1.23ms`. Both take a level with `.level(tracing::Level::DEBUG)`.

Python's `payload_type` field is not logged, because a message here has no
type name.

## Rate limiting

With the `rate-limit` feature, `RateLimitingMiddleware` is a token bucket
on the `governor` crate: it holds up to `burst` tokens, refills at the
given rate, and spends one per request. A request over the limit fails
with the JSON-RPC error -32000, "Rate limit exceeded for client: ID", which
reaches the client even when the server masks error details.
`SlidingWindowRateLimitingMiddleware` remembers the time of each request
and refuses one when the client has made `max_requests` in the last
window, which limits more exactly and keeps up to `max_requests` times per
client.

Every request counts, `server/discover` included; notifications do not.
By default all requests share one limit. `client_id` names the client of a
request, and each ID gets its own bucket or window; derive the ID from
something the server verified, never from a header or `_meta` entry the
client chooses, because a client could then take a fresh limit with every
request. Key by the token's `subject`, the user, qualified by the issuer
when the server accepts tokens from several. Do not key by `client_id`:
it names the application, so when many users sign in through one
application, or through a proxy with one registration, they all share one
bucket and one user can use up the limit for the rest. A request with no
token, or a token with no `subject`, needs a fallback; the example uses
one shared `"anonymous"` bucket for requests with no token, and the
token's `client_id` for a token with no subject. The state of a client
whose bucket has refilled, or whose window is empty, is dropped.

```rust
use fastmcp::{
    FastMCP,
    client::Client,
    middleware::{RateLimitingMiddleware, SlidingWindowRateLimitingMiddleware},
};
use std::time::Duration;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("limited")
        .middleware(
            RateLimitingMiddleware::new(10.0)
                .burst(20)
                .client_id(|message| {
                    let token = message.context().and_then(|ctx| ctx.access_token());
                    match token {
                        None => "anonymous".to_owned(),
                        Some(token) => match &token.subject {
                            Some(subject) => {
                                let issuer = token.claims.get("iss").and_then(|iss| iss.as_str());
                                format!("{}|{subject}", issuer.unwrap_or_default())
                            }
                            None => token.client_id,
                        },
                    }
                }),
        )
        .middleware(
            SlidingWindowRateLimitingMiddleware::new(1000).window(Duration::from_secs(3600)),
        );
    let client = Client::connect(&mcp).await?;

    client.list_tools().await?;
    client.close().await?;
    Ok(())
}
```

## Error handling and retry

`ErrorHandlingMiddleware` logs each error at `ERROR` level, counts it by
kind and method (`error_stats()`, capped at 1000 entries), calls an
`on_error` callback if you set one, and turns the error into a JSON-RPC
error with Python's codes. A JSON-RPC error stays as it is. Any other
error becomes one by what the handler's error wraps, found anywhere in its
chain of sources:

| The error wraps | The client receives |
| --- | --- |
| a `serde_json::Error` | -32602, "Invalid params: ..." |
| an `io::Error` of kind `NotFound` | for `resources/*`, -32002, "Resource not found: ..."; otherwise -32001, "Not found: ..." |
| an `io::Error` of kind `PermissionDenied` | -32000, "Permission denied: ..." |
| an `io::Error` of kind `TimedOut`, or a `tokio::time::error::Elapsed` | -32000, "Request timeout: ..." |
| anything else, or a message | -32603, "Internal error: ..." |

`classify` adds classes of your own, tried first. A failed tool becomes a
JSON-RPC error here, where the server alone sends a tool result with
`isError`; Python does the same, and `keep_errors()` keeps the logging and
counting without the change.

`RetryMiddleware` runs a request again with exponential backoff while its
error is transient: an `io::Error` of kind `ConnectionReset`,
`ConnectionRefused`, `ConnectionAborted`, `BrokenPipe`, or `TimedOut`, or an
`Elapsed`, anywhere in the chain (`is_transient`). `retry_if` replaces that
test. It defaults to three retries after 1, 2, and 4 seconds, at most 60
seconds each. A cancelled request is not retried, and the wait ends with
the cancellation.

A retried tool call runs the tool again, which charges the card twice when
the connection drops after the other side acted. So, unlike Python, the
default retries a `tools/call` only when the tool is annotated `idempotent`
or `read_only`, and retries other methods as Python does. `retry_if`
replaces the default for every method, so a predicate decides for tool calls
too. Whatever decides, a request is not retried while blocking work from an
earlier attempt is still running; see
[Tools](tools.md#timeouts).

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{ErrorHandlingMiddleware, RetryMiddleware},
    protocol::JsonObject,
    tools::Tool,
};
use serde_json::json;
use std::{
    io,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let fetch = Tool::new("fetch", move |_: Context, _: JsonObject| {
        let call = counted.fetch_add(1, Ordering::SeqCst);
        async move {
            match call {
                0 => Err(io::Error::from(io::ErrorKind::ConnectionReset)),
                _ => Ok("fetched"),
            }
        }
    })
    // Without this, the default would not run a failed call again.
    .idempotent(true);
    let errors = ErrorHandlingMiddleware::new();
    let mcp = FastMCP::new("fetcher")
        .tool(fetch)
        .middleware(errors.clone())
        .middleware(RetryMiddleware::new().base_delay(Duration::from_millis(10)));
    let client = Client::connect(&mcp).await?;

    let result = client.call_tool("fetch", json!({})).await?;
    client.close().await?;

    assert_eq!(result.text(), Some("fetched"));
    assert_eq!(calls.load(Ordering::SeqCst), 2);
    assert!(errors.error_stats().is_empty());
    Ok(())
}
```

## Cache responses

Register `ResponseCachingMiddleware` last. It can replay tool calls, resource
reads, rendered prompts, and the tool, resource and prompt lists. Lists
expire after five minutes and other results after an hour. Pagination runs
after the cache, so a single entry covers the whole list.

A hit skips the handler. Cache only repeatable operations and use
`included_tools` to name the tools you want to cache. By default every
tool is eligible. `excluded_tools` always wins. Set a method's TTL to
`Duration::ZERO` to turn it off.

```rust
use fastmcp::{FastMCP, client::Client, middleware::{CacheMethod, ResponseCachingMiddleware}};
use std::time::Duration;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let cache = ResponseCachingMiddleware::new()
        .included_tools(["forecast"])
        .ttl(CacheMethod::ReadResource, Duration::from_secs(30));
    let server = FastMCP::new("weather").middleware(cache.clone());
    let client = Client::connect(&server).await?;
    client.list_tools().await?;
    client.list_tools().await?;
    assert_eq!(cache.statistics(CacheMethod::ListTools).hits, 1);
    client.close().await?;
    Ok(())
}
```

The key hashes the server instance, change counters, method, transport,
verified token and claims, request parameters and metadata, including the
component version. Progress tokens vary per request and are ignored.
Anonymous callers on the same transport can share entries. Use `partition`
to include any other input the handler reads, such as a tenant header.
Use `live` to mark resources that must always be read. By default it
matches `skill://` URIs.

Registry changes, list notifications and resource updates invalidate entries
on this server. The cache bypasses mounted requests and servers with skills, providers,
transforms, extensions, injected tools or middleware following the cache.
Active caller visibility rules bypass it too. Responses that depend on an
authorization check, session access or nested call are never stored. Any
request with data added by `Context::insert` on this context or its parent
bypasses the cache, even if the data was added before dispatch.
Failures, requests for input, continuations and task handles stay out.

The default store is in memory. Use `store` to supply another trusted
[store](storage.md). Treat stored responses as sensitive. The default
`max_item_size` is 1 MiB of JSON per response. At `max_entries` (10,000
by default), the oldest write is evicted first. A cache read failure
runs the handler, and a write failure leaves its answer intact. Call
`statistics` for each method's hits, misses and successful writes.

## Limits on a tool call

`ToolTimeoutMiddleware` ends a tool call that runs past its limit, with a
default and a limit for named tools. `Tool::timeout(duration)` sets the
limit of one tool where it is built. The call's future is dropped at the
deadline, so an async tool stops at its next `.await`, and the client
receives a tool error: "Tool 'x' execution timed out after 5.0s". Python
answers with a JSON-RPC error (-32000) instead; here the answer is a tool
error, which `RetryMiddleware` does not retry by default.

A `#[tool(blocking)]` function is not stopped. It keeps running on its
thread after the answer, and `ctx.is_cancelled()` is true from the deadline
on, so a function that checks it can stop. `RetryMiddleware` does not start
another attempt while one is still running, even with a `retry_if` that
accepts the timeout. `Tool::timeout` also limits each round of an
input-required call and each round of a background task; the middleware
limits only the client's request.

`ResponseLimitingMiddleware` cuts a tool result whose JSON is larger than
`max_size` bytes (1,000,000 by default) to one text block that fits, with
a suffix ("[Response truncated due to size limit]"). It keeps `_meta` and
`isError` and drops structured content. It measures the result as it sees
it, so the identity that the server adds to `_meta` afterward (under
`io.modelcontextprotocol/serverInfo`, about 80 bytes) comes on top. Because
truncated text cannot match a tool's output schema, it also hides the
output schema of the tools it limits from `tools/list`. A result that asks
for input or starts a task is left alone.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{ResponseLimitingMiddleware, ToolTimeoutMiddleware},
    protocol::JsonObject,
    tools::Tool,
};
use serde_json::json;
use std::time::Duration;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let report = Tool::new("report", |_: Context, _: JsonObject| async { "x".repeat(10_000) });
    let slow = Tool::new("slow", |_: Context, _: JsonObject| async {
        tokio::time::sleep(Duration::from_secs(60)).await;
        "done"
    })
    .timeout(Duration::from_millis(50));
    let mcp = FastMCP::new("limited")
        .tools(vec![report, slow])
        .middleware(ResponseLimitingMiddleware::new().max_size(500).tools(["report"]))
        .middleware(ToolTimeoutMiddleware::new().default_limit(Duration::from_secs(30)));
    let client = Client::connect(&mcp).await?;

    let cut = client.call_tool("report", json!({})).await?;
    let late = client.call_tool_raw("slow", json!({})).await?;
    client.close().await?;

    assert!(cut.text().is_some_and(|text| text.ends_with("size limit]")));
    assert_eq!(late.is_error, Some(true));
    Ok(())
}
```

## Inject tools

`ToolInjectionMiddleware` lists tools that no component of the server
provides, and answers calls to them. An injected tool replaces a
registered tool of the same name, in the list and in calls. When two
injecting middleware provide a name, the one added first wins.

A call to an injected tool goes down the chain like any other, and the
server runs the injected tool where it would run a registered one, as in
Python. Middleware added after the injecting one, and the server's
extensions, handle the call, so a timeout, rate limit, or usage report
applies to it wherever you put the injecting middleware.

`ServerHandle::get_tool` finds the injected definition even in middleware
that runs before the injector. During a request it uses the caller's
context to evaluate the guard. Outside a request it returns the definition
without running the guard. HTTP checks `Mcp-Param-*` headers against the
injected tool's schema, and `RetryMiddleware` reads its annotations. An
injected tool cannot run as a background task.

An injected tool passes the same [auth checks](auth-checks.md) as a
registered one: its own `auth` checks hide it, and every `AuthMiddleware`
of the server may refuse it, wherever that middleware sits. For a check of
another kind, give it a guard that says, for each request, what the
caller may do:

- `Access::Allowed`: the caller sees and calls the tool.
- `Access::Hidden`: the caller does not see the tool, and the server answers
  as if the middleware did not provide it, so a registered tool of the
  same name stays.
- `Access::Refused(error)`: the tool is not listed, the registered tool of
  the same name is not listed either, and a call fails with the error. A
  refused injected tool shadows the registered one, so being refused the
  injected tool never reaches the registered one.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Access, InjectedTool, ToolInjectionMiddleware},
    protocol::JsonObject,
    tools::Tool,
};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let version = Tool::new("version", |_: Context, _: JsonObject| async { "1.2.3" });
    let injected = InjectedTool::from(version).guard(|_: &Context| Access::Allowed);
    let mcp = FastMCP::new("injected").middleware(ToolInjectionMiddleware::new([injected]));
    let client = Client::connect(&mcp).await?;

    let result = client.call_tool("version", json!({})).await?;
    client.close().await?;

    assert_eq!(result.text(), Some("1.2.3"));
    Ok(())
}
```

## Usage

`UsageMiddleware` reports each tool call and prompt get to a
`UsageRecorder`, once, with a `Usage`: the method, the name, how long it
took, the `error.type` and `rpc.status_code` the OpenTelemetry MCP
conventions use, and the user. `fastmcp-sdk-otel` records the same facts as
Python's `mcp.server.operation.duration` histogram. A closure of
`Fn(&Context, &Usage)` is a recorder; the `Context` is there for the
attributes that come from the request, such as the protocol version.

A failure is classified by what the client receives: a JSON-RPC error by its
code, a failed tool as `tool_error`, a cancelled request as `cancelled`.
The name is left out when the server has no such component, because it is
then whatever the client sent. The duration runs from when the request
reaches the middleware until the result returns or the operation is cancelled.
If an outer timeout drops the pending operation, usage records its elapsed
time with `error.type=cancelled`. Add usage before middleware that handle
errors or answer without calling `next` to measure the full request.

The user is reported as `UserId` says: `UserId::hashed(salt)`, the default
choice, a keyed SHA-256 digest (HMAC) so usage groups by user without
exporting the identity; `UserId::Raw`, the token's subject or client ID;
or `UserId::Omit`. A hashed ID needs a secret salt, because an unkeyed
digest of a known identity can be recomputed and matched.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Usage, UsageMiddleware, UserId},
    protocol::JsonObject,
    tools::Tool,
};
use serde_json::json;
use std::sync::{Arc, Mutex};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let seen = Arc::new(Mutex::new(Vec::new()));
    let sink = Arc::clone(&seen);
    let usage = UsageMiddleware::new(
        move |_: &Context, usage: &Usage| {
            sink.lock().unwrap().push((usage.method, usage.name.clone()));
        },
        UserId::hashed("a secret salt"),
    );
    let ping = Tool::new("ping", |_: Context, _: JsonObject| async { "pong" });
    let mcp = FastMCP::new("measured").tool(ping).middleware(usage);
    let client = Client::connect(&mcp).await?;

    client.call_tool("ping", json!({})).await?;
    client.close().await?;

    assert_eq!(*seen.lock().unwrap(), [("tools/call", "ping".to_owned())]);
    Ok(())
}
```

## Inline schema references

`schemars` inlines the schemas of nested types, so the tools this crate
builds list schemas with no `$ref`. A tool whose schema comes from
elsewhere, such as a proxied or hand-written one, or a type that refers to
itself, can still have them. `DereferenceRefsMiddleware` inlines the
`$ref` pointers in the input and output schemas in `tools/list` and
removes `$defs`, for clients that do not follow them. A keyword written
beside a `$ref` wins over the target's. Only references that start with
`#` are followed; any other is removed. A schema that refers to itself,
or would grow past 100,000 nodes or 128 levels, keeps its `$defs` and
has only a `$ref` at its root resolved. Python adds this middleware by
default; here you add it when you need it.

```rust
use fastmcp::{FastMCP, client::Client, middleware::DereferenceRefsMiddleware};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("inlined").middleware(DereferenceRefsMiddleware::new());
    let client = Client::connect(&mcp).await?;

    assert!(client.list_tools().await?.is_empty());
    client.close().await?;
    Ok(())
}
```

## Differences from Python FastMCP

- Loggers are `tracing` events, with the target `fastmcp::middleware`,
  and `LoggingMiddleware` does not log `payload_type`.
- A tool timeout is a tool error, not a JSON-RPC error, and the default
  does not retry it.  A `blocking` tool keeps running after its timeout;
  Python waits for its worker thread.
- `RetryMiddleware` retries a `tools/call` by default only when the tool is
  annotated `idempotent` or `read_only`; Python retries every call.
- `RetryMiddleware` and `ErrorHandlingMiddleware` classify errors by the
  Rust error types in the chain, where Python uses exception classes
  (`ConnectionError`, `TimeoutError`, `ValueError`, `FileNotFoundError`,
  and so on). Both take a predicate or a classifier of your own.
- `ErrorHandlingMiddleware::error_stats` keys count by the class of an
  error, such as `Not found:tools/call`, where Python uses the exception's
  class name, which a Rust error does not carry.
- The built-ins follow `mask_error_details`; Python's write exception text
  as it is.
- A rate limiter's client ID function is synchronous.
- `DereferenceRefsMiddleware` is opt-in, and covers tools only: a resource
  template has no parameter schema here.
