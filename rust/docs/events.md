---
title: Events
description: Publish typed events, share history in Redis, and deliver events by poll, stream, or signed webhook.
---

Use the experimental `fastmcp-sdk-events` package to publish typed events
from a server. Its library is `fastmcp_events`. Add it from the same Git
revision as `fastmcp-sdk`. Clients that support the
`io.modelcontextprotocol/events` extension can list the event types, poll
for changes, or receive events as they happen.

## Publish events

Register an event type before starting the server. Its payload must
serialize to a JSON object. Keep the handle that `event` returns and call
`emit` whenever the event happens. If the upstream supplies a stable ID,
use `emit_event` so clients can recognize a replay.

```rust,no_run
use fastmcp::{FastMCP, transport::HttpConfig};
use fastmcp_events::{Event, EventsExtension};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};

/// A CI build finished.
#[derive(Deserialize, Serialize, JsonSchema)]
struct BuildFinished {
    repository: String,
    passed: bool,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let events = EventsExtension::new();
    let builds = events.event::<BuildFinished>("build.finished")?;
    let server = FastMCP::new("ci").extension(events);

    let build = BuildFinished { repository: "api".into(), passed: true };
    builds.emit_event(Event::new(build).id("build-42")).await?;
    server.run_http(HttpConfig::default()).await?;
    Ok(())
}
```

The first `events/poll` without a cursor returns the current position.
To read an event like the one above, the client needs a cursor from before
the emit. Pass the returned cursor to each subsequent poll. Read again
immediately when `hasMore` is true. Otherwise wait `nextPollMs` milliseconds
(30 seconds by default). When `truncated` is true, some events were lost.
Refresh any state that depends on a complete history.

Use `filtered_event` to accept typed subscription arguments. Its filter
receives the caller's context, the event, and the arguments. Check the
caller's access there before returning data. Return `Ok(None)` to skip
one event. A reader or filter can return `EventError::forbidden` to end
a subscription. Clients see the text of an `EventError`, so keep sensitive
details out of it. Other errors produce a generic internal error.

## Stream events

An `events/stream` request stays open. Over HTTP the server sends the
notifications on that request's SSE stream. The first `active` notification
reports the starting cursor, any gap and the heartbeat interval, between
one and 60 seconds. If a reader reports more events or requests an
immediate poll but returns an empty page, the stream waits ten
milliseconds before reading again so it can still send heartbeats and
respond to shutdown. Save each event's cursor and reconnect with it after
a disconnect. Deduplicate by event ID because a partial batch can repeat.

The server reads up to 500 events per batch and writes them directly to
the stream before reading another batch. This keeps a slow client from
building up a separate delivery queue. If one write takes longer than
ten seconds, the server closes the stream and releases its place.

The server accepts 100 open streams per authenticated caller and 10,000
in total. Anonymous streams count only toward the total. Set both limits
with `EventsExtension::builder().stream_limits(per_caller, total)`. Zero
disables the corresponding limit. An excess request fails with -32025.
Use `without_push()` when the host cannot keep a response open.

## Share history across replicas

The default `MemoryLog` keeps the last 1,000 events per type in one
process. With the package's `redis` feature, pass
`RedisEventLog::connect(url).await?` to the builder's `log` method.
All replicas using the same Redis database and log name share events,
source positions and leases. The stream for `build.finished` is
`fastmcp-events:events:build.finished` by default, as in Python FastMCP.
Use `name` to change the prefix and `max_events` to change the approximate
retention of 10,000 events per type. Use standalone Redis. Cluster and
Sentinel are unsupported.

If an upstream keeps its own history, register a `reader` on the event
type. Return a `Batch` after the requested cursor and honor `max_events`.
For a live feed, register a named `source` on the extension. Resume from
`EventFeed::position()`, emit each event, then call `save_position`.
The server restarts a source that exits. Replicas sharing a log use a
lease to run each source on one replica at a time.

## Deliver webhooks

Enable webhooks on a server with [authentication](auth.md). The server
refuses anonymous subscriptions with -32024. This example uses the
`fastmcp-sdk-auth` package to require the `builds:read` scope.

```rust
use std::time::Duration;
use fastmcp::FastMCP;
use fastmcp_auth::{JwtVerifier, RemoteAuthProvider};
use fastmcp_events::{EventsExtension, Webhooks};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};

#[derive(Deserialize, Serialize, JsonSchema)]
struct BuildFinished {
    repository: String,
    passed: bool,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let verifier = JwtVerifier::builder()
        .jwks_uri("https://auth.example.com/.well-known/jwks.json")
        .issuer("https://auth.example.com")
        .audience("https://api.example.com/mcp")
        .required_scopes(["builds:read"])
        .build()?;
    let auth = RemoteAuthProvider::builder(verifier)
        .authorization_server("https://auth.example.com")
        .base_url("https://api.example.com")
        .build()?;
    let delivery = Webhooks::new().timeout(Duration::from_secs(3));
    let events = EventsExtension::builder().webhooks(delivery).build();
    let builds = events.event::<BuildFinished>("build.finished")?;
    let _server = FastMCP::new("ci").auth(auth).extension(events);
    builds.emit(BuildFinished { repository: "api".into(), passed: true }).await?;
    Ok(())
}
```

A client calls `events/subscribe` with an event name, any arguments and a
`delivery` object containing `mode: "webhook"`, an HTTPS URL and a secret
from `new_webhook_secret()`. The server checks that every resolved address
is public, connects to a checked address and follows no redirects.
The receiver must verify the signed challenge and return a JSON object
with the same `challenge` value.

For every POST, call `verify_webhook(&[secret], headers, body, TIMESTAMP_TOLERANCE)`
with the original bytes before parsing or acting on the message. The
default tolerance is five minutes. Handle `verification`, `gap` and
`terminated` control messages separately from events. Deduplicate by
`webhook-id`. Retries and concurrent replicas can deliver the same ID.

Repeat the subscription before `refreshBefore` to renew it and check
`deliveryStatus`. The server grants leases of one minute to one hour by
default. Call `events/unsubscribe` with the same name, arguments and
callback URL to stop. Webhook delivery requires a reader that returns a
cursor, even if the client supplies one. A reader without replay support
can still serve polls and push streams.

Delivery uses the identity from the most recent subscription with an
empty bearer token. The server uses `AccessToken::redacted_claims` to
remove credentials and copies of the bearer token from nested claims
before storage. If the subscription changes while a read is in progress,
the sender discards the result and reads again on its next pass.

Each process runs at most four deliveries per principal and 64 total.
The sender uses `Store::put_if_absent` to claim a subscription before
reading from it. During a slow read, the sender renews its claim halfway
through each term. With the default settings it renews every ten seconds
and another replica can take over twenty seconds after the last renewal.
The sender retries failures for ten minutes by default, except HTTP 410
and 413.

Webhook records include signing secrets. Use `Webhooks::store` with a
protected [store](storage.md) shared by the replicas. Configuring the
event log alone leaves webhook records in process memory.

The `Store` trait offers neither compare-and-swap nor transactions
across keys. The sender checks that it still owns a delivery before
posting. If a renewal fails, the server tries to restore the old
deadlines in the event and client indexes. Another replica can still
write between a check and a write. Retry a failed renewal to repair
the indexes and use `webhook-id` to ignore duplicate deliveries.
