//! Where emitted events are kept between `emit` and the polls, streams, and
//! webhook deliveries that read them: the [`EventLog`] trait, the port of
//! Python `FastMCP`'s `EventLog`.

use std::{sync::Arc, time::Duration, time::SystemTime};

use fastmcp::protocol::JsonObject;
use futures::{FutureExt, future::BoxFuture};

use crate::BoxError;

/// One emitted event as a log keeps it.
#[derive(Clone, Debug, PartialEq)]
pub struct Record {
    /// The event's identifier, the same on every delivery.
    pub id: String,
    /// When the event happened.
    pub timestamp: SystemTime,
    /// The payload, a JSON object.
    pub data: JsonObject,
    /// The event's own `_meta`, or none.
    pub meta: Option<JsonObject>,
}

/// One record a [`LogRead`] holds, with the cursor just after it.
#[derive(Clone, Debug, PartialEq)]
pub struct LogEntry {
    /// The cursor just after the record.
    pub cursor: String,
    /// The record.
    pub record: Record,
}

/// One read from a log, oldest first.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct LogRead {
    /// The records read, each with the cursor after it.
    pub entries: Vec<LogEntry>,
    /// The cursor just before the first entry.
    pub start: String,
    /// The cursor just after the last entry, or `start` when there is none.
    pub cursor: String,
    /// The log could not start where it was asked to, because the cursor
    /// is older than what the log still holds or came from another log, so
    /// events may have been skipped.
    pub truncated: bool,
    /// The read stopped at its count with entries left.
    pub more: bool,
}

/// An ordered, bounded log of emitted events, one per event type name.
///
/// Sources and [`EventType::emit`](crate::EventType::emit) append to it,
/// and polls, streams, and webhook deliveries read from a cursor in it.  A
/// cursor is an opaque string the log hands out, which a client passes back
/// on its next read.  The log also keeps each source's upstream position,
/// and the lease that lets one process at a time run a source.
/// [`MemoryLog`](crate::MemoryLog) is the default.
///
/// Methods that return a future are written as `async fn` in an
/// implementation.  The log is used from many tasks at once.
pub trait EventLog: Send + Sync + 'static {
    /// The cursor after everything logged for `name` so far.
    fn head(&self, name: &str) -> impl Future<Output = Result<String, BoxError>> + Send;

    /// Adds `record` to the end of `name`'s log.
    fn append(
        &self,
        name: &str,
        record: Record,
    ) -> impl Future<Output = Result<(), BoxError>> + Send;

    /// Up to `count` records logged for `name` after `cursor`.
    fn read(
        &self,
        name: &str,
        cursor: &str,
        count: usize,
    ) -> impl Future<Output = Result<LogRead, BoxError>> + Send;

    /// Waits up to `timeout` for a record after `cursor`, and returns
    /// whether one is there.  It returns at once when one already is.  A
    /// cursor of `None` waits for the next record appended.
    fn wait(
        &self,
        name: &str,
        cursor: Option<&str>,
        timeout: Duration,
    ) -> impl Future<Output = Result<bool, BoxError>> + Send;

    /// The upstream position `source` last saved, if any.
    fn source_position(
        &self,
        source: &str,
    ) -> impl Future<Output = Result<Option<String>, BoxError>> + Send;

    /// Remembers `source`'s upstream position.
    fn save_source_position(
        &self,
        source: &str,
        position: &str,
    ) -> impl Future<Output = Result<(), BoxError>> + Send;

    /// Takes or renews the lease to run `source` for `ttl`, and returns
    /// whether `holder` has it, so that of the processes sharing this log,
    /// one at a time runs each source.
    fn hold_source(
        &self,
        source: &str,
        holder: &str,
        ttl: Duration,
    ) -> impl Future<Output = Result<bool, BoxError>> + Send;
}

/// The object-safe form of [`EventLog`] that the extension stores.
pub(crate) trait DynLog: Send + Sync {
    fn head<'a>(&'a self, name: &'a str) -> BoxFuture<'a, Result<String, BoxError>>;
    fn append<'a>(&'a self, name: &'a str, record: Record) -> BoxFuture<'a, Result<(), BoxError>>;
    fn read<'a>(
        &'a self,
        name: &'a str,
        cursor: &'a str,
        count: usize,
    ) -> BoxFuture<'a, Result<LogRead, BoxError>>;
    fn wait<'a>(
        &'a self,
        name: &'a str,
        cursor: Option<&'a str>,
        timeout: Duration,
    ) -> BoxFuture<'a, Result<bool, BoxError>>;
    fn source_position<'a>(
        &'a self,
        source: &'a str,
    ) -> BoxFuture<'a, Result<Option<String>, BoxError>>;
    fn save_source_position<'a>(
        &'a self,
        source: &'a str,
        position: &'a str,
    ) -> BoxFuture<'a, Result<(), BoxError>>;
    fn hold_source<'a>(
        &'a self,
        source: &'a str,
        holder: &'a str,
        ttl: Duration,
    ) -> BoxFuture<'a, Result<bool, BoxError>>;
}

impl<L: EventLog> DynLog for L {
    fn head<'a>(&'a self, name: &'a str) -> BoxFuture<'a, Result<String, BoxError>> {
        EventLog::head(self, name).boxed()
    }

    fn append<'a>(&'a self, name: &'a str, record: Record) -> BoxFuture<'a, Result<(), BoxError>> {
        EventLog::append(self, name, record).boxed()
    }

    fn read<'a>(
        &'a self,
        name: &'a str,
        cursor: &'a str,
        count: usize,
    ) -> BoxFuture<'a, Result<LogRead, BoxError>> {
        EventLog::read(self, name, cursor, count).boxed()
    }

    fn wait<'a>(
        &'a self,
        name: &'a str,
        cursor: Option<&'a str>,
        timeout: Duration,
    ) -> BoxFuture<'a, Result<bool, BoxError>> {
        EventLog::wait(self, name, cursor, timeout).boxed()
    }

    fn source_position<'a>(
        &'a self,
        source: &'a str,
    ) -> BoxFuture<'a, Result<Option<String>, BoxError>> {
        EventLog::source_position(self, source).boxed()
    }

    fn save_source_position<'a>(
        &'a self,
        source: &'a str,
        position: &'a str,
    ) -> BoxFuture<'a, Result<(), BoxError>> {
        EventLog::save_source_position(self, source, position).boxed()
    }

    fn hold_source<'a>(
        &'a self,
        source: &'a str,
        holder: &'a str,
        ttl: Duration,
    ) -> BoxFuture<'a, Result<bool, BoxError>> {
        EventLog::hold_source(self, source, holder, ttl).boxed()
    }
}

/// The log an extension holds.
pub(crate) type SharedLog = Arc<dyn DynLog>;
