//! One event type, whatever its payload type: its listing, its argument
//! check and filter, and the log or reader its events come from.

use std::{
    sync::{Arc, Mutex, MutexGuard, PoisonError},
    time::{Duration, SystemTime},
};

use fastmcp::{Context, protocol::JsonObject};
use futures::future::BoxFuture;
use serde_json::{Value, json};
use tokio::sync::Notify;

use crate::{
    BoxError, Error, EventError, Poll,
    log::{Record, SharedLog},
};

/// How many logged events one poll reads at a time while it filters, as
/// Python `FastMCP`'s `_READ_CHUNK` is.
pub(crate) const READ_CHUNK: usize = 500;

/// An event with its payload as JSON: a logged record, or what a reader
/// returned, which may lack an ID and a timestamp.
#[derive(Clone, Debug, PartialEq)]
pub(crate) struct RawEvent {
    pub(crate) id: Option<String>,
    pub(crate) timestamp: Option<SystemTime>,
    pub(crate) data: JsonObject,
    pub(crate) meta: Option<JsonObject>,
}

impl From<Record> for RawEvent {
    fn from(record: Record) -> Self {
        Self {
            id: Some(record.id),
            timestamp: Some(record.timestamp),
            data: record.data,
            meta: record.meta,
        }
    }
}

/// A batch with its payloads as JSON.
#[derive(Clone, Debug, Default, PartialEq)]
pub(crate) struct RawBatch {
    pub(crate) events: Vec<RawEvent>,
    pub(crate) cursor: Option<String>,
    pub(crate) truncated: bool,
    pub(crate) has_more: bool,
    pub(crate) next_poll: Option<Duration>,
}

/// One read of an event type, as the wire asks for it.
#[derive(Clone, Debug, Default)]
pub(crate) struct PollRequest {
    /// The arguments as the client sent them.
    pub(crate) arguments: JsonObject,
    pub(crate) cursor: Option<String>,
    pub(crate) max_age: Option<Duration>,
    pub(crate) max_events: Option<usize>,
    /// The most events a reader's batch may hold, whatever the reader
    /// returns.  A reader's events have no cursors of their own, so the
    /// events past it are dropped as a gap.
    pub(crate) reader_cap: Option<usize>,
}

/// Checks a subscription's arguments and writes them back with defaults.
pub(crate) type Arguments = Arc<dyn Fn(&JsonObject) -> Result<JsonObject, String> + Send + Sync>;
/// What one subscription, with checked arguments, receives of an event.
pub(crate) type Filter = Arc<
    dyn Fn(&Context, JsonObject, &JsonObject) -> Result<Option<JsonObject>, BoxError> + Send + Sync,
>;
/// A reader, with its payloads as JSON.
pub(crate) type Reader =
    Arc<dyn Fn(Context, Poll) -> BoxFuture<'static, Result<RawBatch, BoxError>> + Send + Sync>;

#[derive(Default)]
struct Listing {
    description: Option<String>,
    meta: Option<JsonObject>,
}

pub(crate) struct Registration {
    name: String,
    payload: JsonObject,
    /// The argument schema, and the check and filter that go with it; none
    /// when the type takes no arguments.
    input: Option<(JsonObject, Arguments, Filter)>,
    log: SharedLog,
    /// Woken after each emit, for the webhook sender.
    emitted: Arc<Notify>,
    listing: Mutex<Listing>,
    reader: Mutex<Option<Reader>>,
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    // Each value behind these locks is replaced in one statement, so a
    // panic cannot leave one half changed.
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

impl Registration {
    pub(crate) fn new(
        name: String,
        payload: JsonObject,
        input: Option<(JsonObject, Arguments, Filter)>,
        log: SharedLog,
        emitted: Arc<Notify>,
    ) -> Self {
        let description = payload
            .get("description")
            .and_then(Value::as_str)
            .map(str::to_owned);
        Self {
            name,
            payload,
            input,
            log,
            emitted,
            listing: Mutex::new(Listing {
                description,
                meta: None,
            }),
            reader: Mutex::new(None),
        }
    }

    pub(crate) fn name(&self) -> &str {
        &self.name
    }

    pub(crate) fn set_description(&self, description: String) {
        lock(&self.listing).description = Some(description);
    }

    pub(crate) fn set_meta(&self, meta: JsonObject) {
        lock(&self.listing).meta = Some(meta);
    }

    pub(crate) fn set_reader(&self, reader: Reader) -> Result<(), Error> {
        let mut current = lock(&self.reader);
        if current.is_some() {
            return Err(Error::InvalidEvent {
                name: self.name.clone(),
                reason: "it already has a reader".to_owned(),
            });
        }
        *current = Some(reader);
        Ok(())
    }

    fn reader(&self) -> Option<Reader> {
        lock(&self.reader).clone()
    }

    pub(crate) fn has_reader(&self) -> bool {
        lock(&self.reader).is_some()
    }

    /// The argument schema, for the `Mcp-Param-*` header check.
    pub(crate) fn input_schema(&self) -> Option<&JsonObject> {
        self.input.as_ref().map(|(schema, ..)| schema)
    }

    /// The event type as `events/list` lists it.
    pub(crate) fn descriptor(&self, push: bool, webhook: bool) -> Value {
        let mut delivery = vec!["poll"];
        if push {
            delivery.push("push");
        }
        if webhook {
            delivery.push("webhook");
        }
        let listing = lock(&self.listing);
        let mut descriptor = json!({
            "name": self.name,
            "delivery": delivery,
            "payloadSchema": self.payload,
        });
        if let Some(description) = &listing.description {
            descriptor["description"] = json!(description);
        }
        if let Some(schema) = self.input_schema() {
            descriptor["inputSchema"] = json!(schema);
        }
        if let Some(meta) = &listing.meta {
            descriptor["_meta"] = json!(meta);
        }
        descriptor
    }

    pub(crate) async fn emit(&self, record: Record) -> Result<(), Error> {
        if self.has_reader() {
            return Err(Error::HasReader(self.name.clone()));
        }
        let appended = self.log.append(&self.name, record).await;
        appended.map_err(|source| Error::Log {
            name: self.name.clone(),
            source,
        })?;
        self.emitted.notify_waiters();
        Ok(())
    }

    pub(crate) async fn head(&self) -> Result<String, BoxError> {
        self.log.head(&self.name).await
    }

    /// A subscription's arguments, checked and with defaults filled in, or
    /// an invalid-params error.
    pub(crate) fn arguments(&self, arguments: &JsonObject) -> Result<JsonObject, EventError> {
        let invalid = |message: String| EventError::new(-32602, message);
        let Some((_, check, _)) = &self.input else {
            if arguments.is_empty() {
                return Ok(JsonObject::new());
            }
            let mut names: Vec<&str> = arguments.keys().map(String::as_str).collect();
            names.sort_unstable();
            let names = names.join(", ");
            return Err(invalid(format!(
                "{} takes no arguments, got {names}",
                self.name
            )));
        };
        check(arguments)
            .map_err(|reason| invalid(format!("Invalid arguments for {}: {reason}", self.name)))
    }

    /// What a subscription with the checked `arguments` receives of `event`.
    fn deliver(
        &self,
        ctx: &Context,
        mut event: RawEvent,
        arguments: &JsonObject,
    ) -> Result<Option<RawEvent>, BoxError> {
        let Some((_, _, filter)) = &self.input else {
            return Ok(Some(event));
        };
        let Some(data) = filter(ctx, event.data, arguments)? else {
            return Ok(None);
        };
        event.data = data;
        Ok(Some(event))
    }

    /// The events after the request's cursor that a subscription with its
    /// arguments receives.  The arguments are checked first, even on a
    /// poll that reads nothing.
    pub(crate) async fn poll(
        &self,
        ctx: &Context,
        request: PollRequest,
    ) -> Result<RawBatch, BoxError> {
        let arguments = self.arguments(&request.arguments)?;
        if let Some(reader) = self.reader() {
            return self.read_upstream(ctx, &reader, request, arguments).await;
        }
        let Some(mut cursor) = request.cursor else {
            let head = self.log.head(&self.name).await?;
            return Ok(RawBatch {
                cursor: Some(head),
                ..RawBatch::default()
            });
        };
        // An age the clock cannot go back by reaches before any event, so
        // it filters nothing.
        let floor = request
            .max_age
            .and_then(|age| SystemTime::now().checked_sub(age));
        let mut events = Vec::new();
        let mut truncated = false;
        loop {
            let read = self.log.read(&self.name, &cursor, READ_CHUNK).await?;
            truncated |= read.truncated;
            let mut before = read.start;
            for entry in read.entries {
                if request.max_events.is_some_and(|max| events.len() >= max) {
                    // Resume at the first event this batch did not look at.
                    return Ok(RawBatch {
                        events,
                        cursor: Some(before),
                        truncated,
                        has_more: true,
                        next_poll: None,
                    });
                }
                before = entry.cursor;
                if floor.is_some_and(|floor| entry.record.timestamp < floor) {
                    truncated = true;
                    continue;
                }
                events.extend(self.deliver(ctx, entry.record.into(), &arguments)?);
            }
            cursor = read.cursor;
            if !read.more {
                return Ok(RawBatch {
                    events,
                    cursor: Some(cursor),
                    truncated,
                    has_more: false,
                    next_poll: None,
                });
            }
        }
    }

    async fn read_upstream(
        &self,
        ctx: &Context,
        reader: &Reader,
        request: PollRequest,
        arguments: JsonObject,
    ) -> Result<RawBatch, BoxError> {
        let poll = Poll {
            arguments: arguments.clone(),
            cursor: request.cursor,
            max_age: request.max_age,
            max_events: request.max_events,
        };
        let mut batch = reader(ctx.clone(), poll).await?;
        if let Some(cap) = request.reader_cap.filter(|cap| batch.events.len() > *cap) {
            // The reader's cursor is after its whole batch, and the events
            // in between have none of their own, so the rest cannot be kept
            // for later: they are dropped, and the gap is reported, so one
            // read never holds or sends more than the cap.
            tracing::warn!(
                parent: None,
                event = self.name,
                cap,
                returned = batch.events.len(),
                "a reader returned more events than asked for, and the rest were dropped"
            );
            batch.events.truncate(cap);
            batch.truncated = true;
        }
        let mut kept = Vec::with_capacity(batch.events.len());
        for event in std::mem::take(&mut batch.events) {
            kept.extend(self.deliver(ctx, event, &arguments)?);
        }
        batch.events = kept;
        Ok(batch)
    }

    /// Waits up to `timeout` for an emit after `cursor`, and returns
    /// whether one arrived.  Nothing is emitted into a reader's type, so
    /// its wait lasts the whole timeout.
    pub(crate) async fn wait(
        &self,
        cursor: Option<&str>,
        timeout: Duration,
    ) -> Result<bool, BoxError> {
        if self.has_reader() {
            tokio::time::sleep(timeout).await;
            return Ok(false);
        }
        self.log.wait(&self.name, cursor, timeout).await
    }
}
