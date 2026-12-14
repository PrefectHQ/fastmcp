//! The typed face of an event type: [`EventType`], and the [`Event`],
//! [`Poll`], and [`Batch`] that readers take and return.

use std::{
    marker::PhantomData,
    sync::Arc,
    time::{Duration, SystemTime},
};

use fastmcp::{Context, protocol::JsonObject};
use futures::FutureExt as _;
use schemars::JsonSchema;
use serde::{Serialize, de::DeserializeOwned};

use crate::{
    BoxError, Error,
    log::Record,
    registration::{RawBatch, RawEvent, Registration},
};

/// A type that can be an event's payload: it serializes to a JSON object,
/// reads back from one, and has a JSON Schema, which `events/list` lists.
pub trait Payload: Serialize + DeserializeOwned + JsonSchema + Send + Sync + 'static {}

impl<T: Serialize + DeserializeOwned + JsonSchema + Send + Sync + 'static> Payload for T {}

/// One occurrence of an event with a payload of type `T`, as a reader
/// returns it or [`EventType::emit_event`] records it.
#[derive(Clone, Debug, PartialEq)]
pub struct Event<T> {
    /// The payload.
    pub data: T,
    /// The upstream's stable identifier for the occurrence.  Set it
    /// whenever there is one: clients drop repeats by it, and an event
    /// without one gets a new random ID each time it is read.
    pub id: Option<String>,
    /// When the event happened, or `None` for now.
    pub timestamp: Option<SystemTime>,
    /// The event's own `_meta`.
    pub meta: Option<JsonObject>,
}

impl<T> Event<T> {
    /// An event with `data` and no ID, timestamp, or `_meta`.
    pub fn new(data: T) -> Self {
        Self {
            data,
            id: None,
            timestamp: None,
            meta: None,
        }
    }

    /// The event with the upstream's identifier `id`.
    #[must_use]
    pub fn id(mut self, id: impl Into<String>) -> Self {
        self.id = Some(id.into());
        self
    }

    /// The event with the time it happened.
    #[must_use]
    pub fn timestamp(mut self, timestamp: SystemTime) -> Self {
        self.timestamp = Some(timestamp);
        self
    }

    /// The event with its own `_meta`.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }
}

/// One read a reader serves: an `events/poll`, one round of an
/// `events/stream`, or one round of webhook delivery.
#[derive(Clone, Debug, Default, PartialEq)]
#[non_exhaustive]
pub struct Poll {
    /// The subscription's arguments, checked against the event type's
    /// argument type and written back from it, so defaults are filled in.
    pub arguments: JsonObject,
    /// Where to read from.  `None` means "start from now": return no
    /// events, only the current position.
    pub cursor: Option<String>,
    /// The age of the oldest event the client wants, or `None` for any age.
    pub max_age: Option<Duration>,
    /// How many events the client wants at most, or `None` for no limit.
    /// A reader returns no more, with the cursor after the last one it
    /// returns, and sets `has_more` when more remain.  The extension drops
    /// the events of a longer batch past this count and reports a gap,
    /// since the reader's cursor is after all of them.
    pub max_events: Option<usize>,
}

/// What a reader returns for one [`Poll`].
#[derive(Clone, Debug, PartialEq)]
pub struct Batch<T> {
    /// The events after the poll's cursor, oldest first.
    pub events: Vec<Event<T>>,
    /// The position after `events`, which the client passes back on its
    /// next poll.  `None` for an event type with no replay.
    pub cursor: Option<String>,
    /// Events between the poll's cursor and `events` were lost.
    pub truncated: bool,
    /// More events are ready after `cursor`.
    pub has_more: bool,
    /// How long the client waits before it polls again, or `None` for the
    /// extension's poll interval.
    pub next_poll: Option<Duration>,
}

impl<T> Default for Batch<T> {
    fn default() -> Self {
        Self {
            events: Vec::new(),
            cursor: None,
            truncated: false,
            has_more: false,
            next_poll: None,
        }
    }
}

/// An event type a server offers, whose events have payloads of type `T`.
/// [`EventsExtension::event`](crate::EventsExtension::event) and
/// [`EventsExtension::filtered_event`](crate::EventsExtension::filtered_event)
/// declare one.  Its events come from [`emit`](Self::emit), directly or
/// from a source, or from a reader set with [`reader`](Self::reader).
///
/// It is cheap to clone, and every clone is the same event type.
pub struct EventType<T> {
    registration: Arc<Registration>,
    payload: PhantomData<fn(T) -> T>,
}

impl<T> Clone for EventType<T> {
    fn clone(&self) -> Self {
        Self {
            registration: Arc::clone(&self.registration),
            payload: PhantomData,
        }
    }
}

impl<T> std::fmt::Debug for EventType<T> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("EventType")
            .field("name", &self.registration.name())
            .finish_non_exhaustive()
    }
}

impl<T: Payload> EventType<T> {
    pub(crate) fn new(registration: Arc<Registration>) -> Self {
        Self {
            registration,
            payload: PhantomData,
        }
    }

    /// The event type's name.
    pub fn name(&self) -> &str {
        self.registration.name()
    }

    /// Sets what the event means and when it fires, as `events/list` shows
    /// it.  The default is the payload type's doc comment.
    #[must_use]
    pub fn description(self, description: impl Into<String>) -> Self {
        self.registration.set_description(description.into());
        self
    }

    /// Sets the event type's `_meta` in `events/list`.
    #[must_use]
    pub fn meta(self, meta: JsonObject) -> Self {
        self.registration.set_meta(meta);
        self
    }

    /// Serves the event type from an upstream's history with `read`,
    /// instead of from the extension's log.  The extension checks the
    /// subscription's arguments first, and applies the type's filter to
    /// each event read.
    ///
    /// `read` gets the request's context, or during webhook delivery a
    /// context whose [`access_token`](Context::access_token) is the
    /// subscriber's.  An [`EventError`](crate::EventError) with
    /// [`NOT_FOUND`](crate::NOT_FOUND), [`FORBIDDEN`](crate::FORBIDDEN), or
    /// [`UNSUPPORTED`](crate::UNSUPPORTED) ends a stream or webhook
    /// subscription; any other error fails one read.
    ///
    /// # Errors
    ///
    /// [`Error::InvalidEvent`] when the type already has a reader.
    pub fn reader<F, Fut>(&self, read: F) -> Result<(), Error>
    where
        F: Fn(Context, Poll) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<Batch<T>, BoxError>> + Send + 'static,
    {
        let name = self.name().to_owned();
        self.registration.set_reader(Arc::new(move |ctx, poll| {
            let name = name.clone();
            read(ctx, poll)
                .map(move |batch| raw_batch(&name, batch?))
                .boxed()
        }))
    }

    /// Records that an event with `payload` happened, for every
    /// subscription that wants it: open streams of the type wake at once,
    /// and polls and webhook deliveries read it next time.
    ///
    /// # Errors
    ///
    /// [`Error::HasReader`] when the type has a reader, [`Error::Payload`]
    /// when the payload does not serialize to a JSON object, and
    /// [`Error::Log`] when the log fails.
    pub async fn emit(&self, payload: T) -> Result<(), Error> {
        self.emit_event(Event::new(payload)).await
    }

    /// [`emit`](Self::emit) with the event's ID, timestamp, or `_meta`.  An
    /// event without an ID gets a random one, which every delivery shares,
    /// and one without a timestamp gets now.
    ///
    /// # Errors
    ///
    /// The errors of [`emit`](Self::emit).
    pub async fn emit_event(&self, event: Event<T>) -> Result<(), Error> {
        let name = self.name();
        let data = to_object(&event.data).map_err(|reason| Error::Payload {
            name: name.to_owned(),
            reason,
        })?;
        let record = Record {
            id: event.id.unwrap_or_else(crate::wire::new_event_id),
            timestamp: event.timestamp.unwrap_or_else(SystemTime::now),
            data,
            meta: event.meta,
        };
        self.registration.emit(record).await
    }

    /// The cursor after every event logged for this type so far.  A client
    /// that polls from it receives the events emitted after this call.
    ///
    /// # Errors
    ///
    /// The log's error.
    pub async fn head(&self) -> Result<String, BoxError> {
        self.registration.head().await
    }
}

/// `value` as a JSON object, or why it is not one.
pub(crate) fn to_object<T: Serialize>(value: &T) -> Result<JsonObject, String> {
    match serde_json::to_value(value) {
        Ok(serde_json::Value::Object(object)) => Ok(object),
        Ok(other) => Err(format!("it serialized to {other}")),
        Err(error) => Err(error.to_string()),
    }
}

fn raw_batch<T: Serialize>(name: &str, batch: Batch<T>) -> Result<RawBatch, BoxError> {
    let events = batch.events.into_iter().map(|event| {
        let data = to_object(&event.data).map_err(|reason| Error::Payload {
            name: name.to_owned(),
            reason,
        })?;
        Ok::<_, BoxError>(RawEvent {
            id: event.id,
            timestamp: event.timestamp,
            data,
            meta: event.meta,
        })
    });
    Ok(RawBatch {
        events: events.collect::<Result<_, _>>()?,
        cursor: batch.cursor,
        truncated: batch.truncated,
        has_more: batch.has_more,
        next_poll: batch.next_poll,
    })
}
