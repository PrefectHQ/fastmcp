//! `events/stream`: one push subscription, held open on its request.

use std::time::Duration;

use fastmcp::{
    Context, ProtocolError,
    protocol::{CustomNotification, JsonObject, ServerNotification},
};
use serde_json::{Value, json};
use tokio::time::Instant;

use crate::{
    EventError, EventsExtension, UNSUPPORTED,
    error::{MASKED_FRAME, MASKED_RESPONSE, TERMINAL_CODES, masked},
    registration::{PollRequest, RawBatch, Registration},
    wire::{StreamParams, at_least, occurrence},
};

/// The `_meta` key whose value names the `events/stream` request a
/// notification belongs to: the request's JSON-RPC ID.
const SUBSCRIPTION_ID: &str = "io.modelcontextprotocol/subscriptionId";

/// The heartbeat interval a stream grants: what the client asks for,
/// within these bounds, as Python grants it.
const DEFAULT_HEARTBEAT_MS: u64 = 30_000;
const MIN_HEARTBEAT_MS: u64 = 1_000;
const MAX_HEARTBEAT_MS: u64 = 60_000;

/// The most events one read of a stream holds.  A longer backlog is read
/// in turns, so a stream holds at most this many events however far
/// behind its cursor is.
const STREAM_BATCH: usize = 500;

/// Even an immediately ready reader must leave time for shutdown and
/// heartbeats when it keeps returning empty pages.
const EMPTY_PAGE_DELAY: Duration = Duration::from_millis(10);

/// How long one frame may take to reach the client.  A client too slow to
/// take its frames loses the stream instead of growing a queue.
const PUSH_TIMEOUT: Duration = Duration::from_secs(10);

/// The code of the error that ends a stream when the server shuts down.
/// Clients read it as a stream cut off, as they read a closed connection,
/// and open the stream again from their cursor.
const SHUTTING_DOWN: i32 = -32000;

/// One open stream: where its frames go, and when it last sent one.
struct Push<'a> {
    peer: &'a rmcp::Peer<rmcp::RoleServer>,
    id: Value,
    heartbeat: Duration,
    last_sent: Instant,
}

/// The stream could not send a frame, so it ends.
struct Failed;

impl Push<'_> {
    /// Sends one `notifications/events/<kind>` frame.  An event's own
    /// `_meta` rides along, but the subscription ID routes the frame, so it
    /// wins a clash.
    async fn send(
        &mut self,
        kind: &str,
        mut fields: JsonObject,
        meta: Option<JsonObject>,
    ) -> Result<(), Failed> {
        let mut meta = meta.unwrap_or_default();
        meta.insert(SUBSCRIPTION_ID.to_owned(), self.id.clone());
        fields.insert("_meta".to_owned(), Value::Object(meta));
        let notification = CustomNotification::new(
            format!("notifications/events/{kind}"),
            Some(Value::Object(fields)),
        );
        let sent = tokio::time::timeout(
            PUSH_TIMEOUT,
            self.peer
                .send_notification(ServerNotification::CustomNotification(notification)),
        )
        .await;
        self.last_sent = Instant::now();
        match sent {
            Ok(Ok(())) => Ok(()),
            _ => Err(Failed),
        }
    }

    async fn active(&mut self, cursor: Option<&str>, truncated: bool) -> Result<(), Failed> {
        let heartbeat = u64::try_from(self.heartbeat.as_millis()).unwrap_or(MAX_HEARTBEAT_MS);
        let fields =
            object(json!({ "cursor": cursor, "truncated": truncated, "heartbeatMs": heartbeat }));
        self.send("active", fields, None).await
    }
}

fn object(value: Value) -> JsonObject {
    serde_json::from_value(value).unwrap_or_default()
}

fn unsupported(message: &str) -> EventError {
    EventError::new(UNSUPPORTED, message)
        .with_data(json!({ "feature": "deliveryMode", "value": "push" }))
}

fn send_failed(_: Failed) -> ProtocolError {
    ProtocolError::internal(MASKED_RESPONSE)
}

impl EventsExtension {
    /// Serves one `events/stream` subscription: it pushes the events after
    /// the request's cursor, then waits for an emit or the poll interval
    /// and reads again, sending a heartbeat whenever the granted interval
    /// passes with nothing else sent.  It ends when a read fails with an
    /// error that ends the subscription, which it sends as
    /// `notifications/events/terminated`, when a frame cannot be sent, or
    /// when the client goes away or the server shuts down.
    pub(crate) async fn stream(
        &self,
        ctx: Context,
        params: StreamParams,
    ) -> Result<Value, ProtocolError> {
        if !self.shared().push {
            return Err(unsupported("Push delivery is not offered by this server").into());
        }
        // Every request a method serves is live, so it has a peer.
        let peer = ctx
            .peer()
            .ok_or(unsupported("This server's transport cannot carry a stream"))?;
        let max_age = at_least("maxAgeMs", params.max_age_ms, 0)?.map(Duration::from_millis);
        let heartbeat = at_least("heartbeatMs", params.heartbeat_ms, 1)?
            .unwrap_or(DEFAULT_HEARTBEAT_MS)
            .clamp(MIN_HEARTBEAT_MS, MAX_HEARTBEAT_MS);
        let (registration, arguments) =
            self.subscription(&ctx, &params.name, params.arguments.clone())?;
        let _place = self.open_stream(&ctx)?;
        let id = serde_json::to_value(ctx.request_id()).unwrap_or(Value::Null);
        let mut push = Push {
            peer,
            id: id.clone(),
            heartbeat: Duration::from_millis(heartbeat),
            last_sent: Instant::now(),
        };
        let serve = self.serve_stream(&ctx, &mut push, &registration, arguments, &params, max_age);
        tokio::select! {
            served = serve => served?,
            () = ctx.cancelled() => {
                return Err(EventError::new(SHUTTING_DOWN, "The server is shutting down").into());
            }
        }
        Ok(json!({ "_meta": { SUBSCRIPTION_ID: id }, "resultType": "complete" }))
    }

    async fn serve_stream(
        &self,
        ctx: &Context,
        push: &mut Push<'_>,
        registration: &Registration,
        arguments: JsonObject,
        params: &StreamParams,
        max_age: Option<Duration>,
    ) -> Result<(), ProtocolError> {
        let name = &params.name;
        let read = |cursor: Option<String>, max_age: Option<Duration>| PollRequest {
            arguments: arguments.clone(),
            cursor,
            max_age,
            max_events: Some(STREAM_BATCH),
            reader_cap: Some(STREAM_BATCH),
        };
        let mut batch = registration
            .poll(ctx, read(params.cursor.clone(), max_age))
            .await
            .map_err(|error| masked(name, &error, MASKED_RESPONSE))?;
        // A backlog's cursor is the position after all of it, so a client
        // that stops partway must still hold the position it asked from.
        let mut cursor = match &params.cursor {
            Some(asked) if !batch.events.is_empty() => Some(asked.clone()),
            _ => batch.cursor.clone(),
        };
        push.active(cursor.as_deref(), batch.truncated)
            .await
            .map_err(send_failed)?;
        loop {
            let last = batch.events.len();
            // Release each payload as it is sent. An idle stream may wait
            // for a long time before it reads the next batch.
            for (position, event) in batch.events.drain(..).enumerate() {
                // Only the batch's cursor is known, so it rides the last
                // event; earlier ones keep the position before the batch.
                let after = if position + 1 == last {
                    &batch.cursor
                } else {
                    &cursor
                };
                let mut fields = object(occurrence(name, &event));
                let meta = fields.remove("_meta").map(object);
                fields.insert("cursor".to_owned(), json!(after));
                push.send("event", fields, meta)
                    .await
                    .map_err(send_failed)?;
            }
            cursor.clone_from(&batch.cursor);
            let interval = self.next_poll(&batch);
            if last == 0 && (batch.has_more || interval.is_zero()) {
                self.idle(push, registration, cursor.as_deref(), EMPTY_PAGE_DELAY)
                    .await?;
            } else if !batch.has_more {
                self.idle(push, registration, cursor.as_deref(), interval)
                    .await?;
            }
            batch = match registration.poll(ctx, read(cursor.clone(), None)).await {
                Ok(batch) => batch,
                Err(error) => {
                    let error = masked(name, &error, MASKED_FRAME);
                    let fields = object(json!({ "error": error.to_json() }));
                    if TERMINAL_CODES.contains(&error.code()) {
                        push.send("terminated", fields, None)
                            .await
                            .map_err(send_failed)?;
                        return Ok(());
                    }
                    push.send("error", fields, None)
                        .await
                        .map_err(send_failed)?;
                    RawBatch {
                        cursor: cursor.clone(),
                        ..RawBatch::default()
                    }
                }
            };
            if batch.truncated {
                // As on the first batch: a gap whose events are still to
                // come keeps the position before them, so a client that
                // persists this cursor and stops never skips the batch.
                let at = if batch.events.is_empty() {
                    &batch.cursor
                } else {
                    &cursor
                };
                push.active(at.as_deref(), true)
                    .await
                    .map_err(send_failed)?;
            }
        }
    }

    /// Waits up to `interval` for an event after `cursor`, sending a
    /// heartbeat whenever the stream's heartbeat interval passes with
    /// nothing sent.
    async fn idle(
        &self,
        push: &mut Push<'_>,
        registration: &Registration,
        cursor: Option<&str>,
        interval: Duration,
    ) -> Result<(), ProtocolError> {
        let deadline = Instant::now() + interval;
        loop {
            let now = Instant::now();
            if now >= deadline {
                return Ok(());
            }
            let heartbeat_at = push.last_sent + push.heartbeat;
            if now >= heartbeat_at {
                let fields = object(json!({ "cursor": cursor }));
                push.send("heartbeat", fields, None)
                    .await
                    .map_err(send_failed)?;
                continue;
            }
            let timeout = deadline.min(heartbeat_at) - now;
            let arrived = registration
                .wait(cursor, timeout)
                .await
                .map_err(|error| masked(registration.name(), &error, MASKED_RESPONSE))?;
            if arrived {
                return Ok(());
            }
        }
    }
}
