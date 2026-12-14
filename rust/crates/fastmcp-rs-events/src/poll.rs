//! `events/list` and `events/poll`, and what both share with
//! `events/stream` and the webhook methods: finding the event type a
//! request names after checking its headers.

use std::{sync::Arc, time::Duration};

use fastmcp::{Context, ProtocolError, protocol::JsonObject};
use serde_json::{Value, json};

use crate::{
    EventError, EventsExtension, NOT_FOUND,
    error::{MASKED_RESPONSE, masked},
    registration::{PollRequest, RawBatch, Registration},
    wire::{ListParams, PollParams, at_least, check_headers, occurrence},
};

impl EventsExtension {
    /// Answers `events/list` with every event type, sorted by name, in one
    /// page.
    pub(crate) fn list(&self, _: Context, _: ListParams) -> Value {
        let push = self.shared().push;
        let webhook = self.shared().webhooks.is_some();
        let events: Vec<Value> = self
            .registrations()
            .iter()
            .map(|r| r.descriptor(push, webhook))
            .collect();
        json!({ "events": events, "resultType": "complete" })
    }

    /// The event type a poll, stream, or webhook request names, after
    /// checking the request's headers, and the arguments it sent.
    pub(crate) fn subscription(
        &self,
        ctx: &Context,
        name: &str,
        arguments: Option<JsonObject>,
    ) -> Result<(Arc<Registration>, JsonObject), EventError> {
        let registration = self.registration(name);
        let arguments = arguments.unwrap_or_default();
        let input = registration.as_ref().and_then(|r| r.input_schema());
        check_headers(ctx, name, input, &arguments)?;
        let registration = registration.ok_or_else(|| not_found(name))?;
        Ok((registration, arguments))
    }

    /// Answers `events/poll` with the events after the request's cursor.
    pub(crate) async fn poll(
        &self,
        ctx: Context,
        params: PollParams,
    ) -> Result<Value, ProtocolError> {
        let max_age = at_least("maxAgeMs", params.max_age_ms, 0)?.map(Duration::from_millis);
        let max_events = at_least("maxEvents", params.max_events, 1)?
            .map(|max| usize::try_from(max).unwrap_or(usize::MAX));
        let (registration, arguments) = self.subscription(&ctx, &params.name, params.arguments)?;
        let request = PollRequest {
            arguments,
            cursor: params.cursor,
            max_age,
            max_events,
            reader_cap: max_events,
        };
        let batch = registration
            .poll(&ctx, request)
            .await
            .map_err(|error| masked(&params.name, &error, MASKED_RESPONSE))?;
        let events: Vec<Value> = batch
            .events
            .iter()
            .map(|event| occurrence(&params.name, event))
            .collect();
        Ok(json!({
            "events": events,
            "cursor": batch.cursor,
            "truncated": batch.truncated,
            "hasMore": batch.has_more,
            "nextPollMs": self.next_poll(&batch).as_millis(),
            "resultType": "complete",
        }))
    }

    /// How long to wait after `batch` before reading again.
    pub(crate) fn next_poll(&self, batch: &RawBatch) -> Duration {
        batch.next_poll.unwrap_or(self.shared().poll_interval)
    }
}

/// The -32023 error for an event type the server does not offer.
fn not_found(name: &str) -> EventError {
    EventError::new(NOT_FOUND, format!("Unknown event: {name}"))
        .with_data(json!({ "kind": "event" }))
}
