//! [`RedisEventLog`], an event log kept in Redis, so replicas share it and
//! cursors survive a restart.  The port of Python `FastMCP`'s
//! `RedisEventLog`, in the same keys and records, so a Python server and a
//! Rust server pointed at one Redis read each other's events.

use std::{collections::HashMap, time::Duration};

use redis::{
    AsyncConnectionConfig, Client, RedisError, Value,
    aio::{ConnectionManager, ConnectionManagerConfig},
    streams::StreamReadReply,
};
use serde_json::json;

use crate::{
    BoxError,
    log::{EventLog, LogEntry, LogRead, Record},
    wire::{format_time, new_event_id, parse_time},
};

/// The cursor before anything a stream holds.
const START: &str = "0-0";

/// How many events per type a [`RedisEventLog`] keeps by default, as
/// Python's does.
pub const DEFAULT_REDIS_MAX_EVENTS: usize = 10_000;

/// The name a [`RedisEventLog`]'s keys start with by default, as Python's
/// do.
pub const DEFAULT_REDIS_NAME: &str = "fastmcp-events";

/// How much longer than its `BLOCK` a wait gives Redis to answer, so the
/// connection's own timeout never ends a wait that Redis is still serving.
const BLOCK_MARGIN: Duration = Duration::from_secs(1);

/// Keeps about the last `max_events` emitted events per type in a Redis
/// stream, as Python `FastMCP`'s `RedisEventLog` does.
///
/// Every server pointed at the same Redis and [`name`](Self::name) reads
/// and writes the same log, so an event emitted on one replica reaches
/// subscribers polling any of them, and a client's cursor stays valid
/// across restarts.  A cursor is the Redis stream ID of the last event the
/// client has seen.  Sources keep their positions and leases here too, so
/// replicas take turns running each one.
///
/// Each type's log is the stream `{name}:events:{type}`, written with
/// `XADD ... MAXLEN`, and each source's position and lease are the keys
/// `{name}:events-source:{source}` and `{name}:events-source-lease:{source}`:
/// the keys Python's log writes through Docket on a standalone Redis.
/// Redis Cluster and Sentinel are not supported.
///
/// Commands share one multiplexed connection, and each wait opens a
/// connection of its own, because `XREAD BLOCK` holds its connection
/// until it answers.
#[derive(Clone)]
pub struct RedisEventLog {
    client: Client,
    connection: ConnectionManager,
    name: String,
    max_events: usize,
}

impl std::fmt::Debug for RedisEventLog {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RedisEventLog")
            .field("name", &self.name)
            .field("max_events", &self.max_events)
            .finish_non_exhaustive()
    }
}

impl RedisEventLog {
    /// Connects to the Redis server at `url`, such as
    /// `redis://localhost:6379/0`.
    ///
    /// # Errors
    ///
    /// Returns the error of a URL that does not parse or a server that
    /// cannot be reached.
    pub async fn connect(url: &str) -> Result<Self, RedisError> {
        let client = Client::open(url)?;
        let connection = client.get_connection_manager().await?;
        Ok(Self::with_connection(client, connection))
    }

    /// A log on `client` that connects on its first command.
    ///
    /// # Errors
    ///
    /// Returns the error of a client whose settings the connection
    /// manager refuses.
    pub fn new(client: Client) -> Result<Self, RedisError> {
        let connection = client.get_connection_manager_lazy(ConnectionManagerConfig::new())?;
        Ok(Self::with_connection(client, connection))
    }

    fn with_connection(client: Client, connection: ConnectionManager) -> Self {
        Self {
            client,
            connection,
            name: DEFAULT_REDIS_NAME.to_owned(),
            max_events: DEFAULT_REDIS_MAX_EVENTS,
        }
    }

    /// The log with its keys under `name` instead of
    /// [`DEFAULT_REDIS_NAME`].
    #[must_use]
    pub fn name(mut self, name: impl Into<String>) -> Self {
        self.name = name.into();
        self
    }

    /// The log keeping about `max_events` events per type, at least one,
    /// instead of [`DEFAULT_REDIS_MAX_EVENTS`].
    #[must_use]
    pub fn max_events(mut self, max_events: usize) -> Self {
        self.max_events = max_events.max(1);
        self
    }

    fn stream_key(&self, event: &str) -> String {
        format!("{}:events:{event}", self.name)
    }

    fn position_key(&self, source: &str) -> String {
        format!("{}:events-source:{source}", self.name)
    }

    fn lease_key(&self, source: &str) -> String {
        format!("{}:events-source-lease:{source}", self.name)
    }

    /// The stream's `XINFO STREAM` fields, or `None` when it does not exist.
    async fn info(&self, key: &str) -> Result<Option<HashMap<String, Value>>, RedisError> {
        let mut connection = self.connection.clone();
        let exists: bool = redis::cmd("EXISTS")
            .arg(key)
            .query_async(&mut connection)
            .await?;
        if !exists {
            return Ok(None);
        }
        let info = redis::cmd("XINFO")
            .arg("STREAM")
            .arg(key)
            .query_async(&mut connection)
            .await?;
        Ok(Some(info))
    }

    /// Where a read after `cursor` started, and whether it may have skipped
    /// events.
    fn gap(
        &self,
        info: &HashMap<String, Value>,
        cursor: &str,
        position: (u64, u64),
    ) -> (String, bool) {
        let last = info.get("last-generated-id").and_then(text);
        let ahead = last.filter(|last| order(last).is_some_and(|last| position > last));
        if let Some(last) = ahead {
            // Ahead of anything this log wrote: it was reset under the client.
            return (last, true);
        }
        // Redis 7 counts every entry ever added; when that is more than it
        // holds, it has trimmed some.  Older Redis does not say, and a full
        // stream may have been trimmed.  Either way a cursor older than the
        // oldest kept event may have missed some, so report a possible gap.
        let length = info.get("length").and_then(number).unwrap_or_default();
        let added = info.get("entries-added").and_then(number);
        let trimmed = added.map_or(length >= self.max_events as u64, |added| added > length);
        let first = info
            .get("first-entry")
            .and_then(first_id)
            .and_then(|id| order(&id));
        let skipped = trimmed && first.is_some_and(|first| position < first);
        (cursor.to_owned(), skipped)
    }
}

/// A stream ID's milliseconds and sequence, or `None` for text that is not
/// one, such as a cursor from another log.
fn order(id: &str) -> Option<(u64, u64)> {
    let (milliseconds, sequence) = id.split_once('-')?;
    let digits = |part: &str| !part.is_empty() && part.bytes().all(|b| b.is_ascii_digit());
    if !digits(milliseconds) || !digits(sequence) {
        return None;
    }
    Some((milliseconds.parse().ok()?, sequence.parse().ok()?))
}

fn text(value: &Value) -> Option<String> {
    redis::from_redis_value_ref(value).ok()
}

fn number(value: &Value) -> Option<u64> {
    redis::from_redis_value_ref(value).ok()
}

/// The ID of `XINFO STREAM`'s `first-entry`, which is `[id, fields]`, or
/// nil for an empty stream.
fn first_id(value: &Value) -> Option<String> {
    match value {
        Value::Array(entry) => entry.first().and_then(text),
        _ => None,
    }
}

/// A record as Python's log writes it in the field `event`.
fn encode(record: &Record) -> String {
    json!({
        "data": record.data,
        "event_id": record.id,
        "timestamp": format_time(record.timestamp),
        "meta": record.meta,
    })
    .to_string()
}

/// The record in an entry's `event` field.  A record without an ID gets a
/// new one, and one without a readable timestamp gets now, which keeps it
/// from looking older than any age limit, as Python skips the age check
/// for it.
fn decode(fields: &HashMap<String, Value>) -> Result<Record, BoxError> {
    let raw = fields
        .get("event")
        .and_then(text)
        .ok_or("an event log entry has no event field")?;
    let mut record: serde_json::Map<String, serde_json::Value> = serde_json::from_str(&raw)?;
    let Some(serde_json::Value::Object(data)) = record.remove("data") else {
        return Err("an event log entry's data is not an object".into());
    };
    let field = |value: Option<serde_json::Value>| match value {
        Some(serde_json::Value::String(text)) => Some(text),
        _ => None,
    };
    let meta = match record.remove("meta") {
        Some(serde_json::Value::Object(meta)) => Some(meta),
        _ => None,
    };
    Ok(Record {
        id: field(record.remove("event_id")).unwrap_or_else(new_event_id),
        timestamp: field(record.remove("timestamp"))
            .and_then(|at| parse_time(&at))
            .unwrap_or_else(std::time::SystemTime::now),
        data,
        meta,
    })
}

impl EventLog for RedisEventLog {
    async fn head(&self, name: &str) -> Result<String, BoxError> {
        let info = self.info(&self.stream_key(name)).await?;
        let last = info
            .as_ref()
            .and_then(|info| info.get("last-generated-id"))
            .and_then(text);
        Ok(last.unwrap_or_else(|| START.to_owned()))
    }

    async fn append(&self, name: &str, record: Record) -> Result<(), BoxError> {
        let mut connection = self.connection.clone();
        redis::cmd("XADD")
            .arg(self.stream_key(name))
            .arg("MAXLEN")
            .arg(self.max_events)
            .arg("*")
            .arg("event")
            .arg(encode(&record))
            .query_async::<String>(&mut connection)
            .await?;
        Ok(())
    }

    async fn read(&self, name: &str, cursor: &str, count: usize) -> Result<LogRead, BoxError> {
        let key = self.stream_key(name);
        let position = order(cursor);
        let from = if position.is_some() { cursor } else { START };
        let mut connection = self.connection.clone();
        let reply: Option<StreamReadReply> = redis::cmd("XREAD")
            .arg("COUNT")
            .arg(count + 1)
            .arg("STREAMS")
            .arg(&key)
            .arg(from)
            .query_async(&mut connection)
            .await?;
        // Read the trim bookkeeping after the entries: a trim that removed
        // unread events before the read shows up here, even when another
        // replica appended in between.  A trim after it can only report a
        // gap that did not happen, never hide one.
        let info = self.info(&key).await?;
        let rows = reply
            .into_iter()
            .flat_map(|reply| reply.keys)
            .flat_map(|key| key.ids);
        let mut entries = rows
            .map(|row| {
                Ok(LogEntry {
                    record: decode(&row.map)?,
                    cursor: row.id,
                })
            })
            .collect::<Result<Vec<_>, BoxError>>()?;
        let more = entries.len() > count;
        entries.truncate(count);
        let (start, truncated) = match (info, position) {
            // No stream yet: nothing was ever emitted for this type.
            (None, _) => (START.to_owned(), cursor != START),
            // Not a stream ID: a cursor from another log, replayed as a gap.
            (Some(_), None) => (START.to_owned(), true),
            (Some(info), Some(position)) => self.gap(&info, cursor, position),
        };
        Ok(LogRead {
            cursor: entries
                .last()
                .map_or_else(|| start.clone(), |e| e.cursor.clone()),
            entries,
            start,
            truncated,
            more,
        })
    }

    async fn wait(
        &self,
        name: &str,
        cursor: Option<&str>,
        timeout: Duration,
    ) -> Result<bool, BoxError> {
        let block = timeout.max(Duration::from_millis(1));
        let config = AsyncConnectionConfig::new().set_response_timeout(Some(block + BLOCK_MARGIN));
        let mut connection = self
            .client
            .get_multiplexed_async_connection_with_config(&config)
            .await?;
        // A cursor that is not a stream ID waits for anything the stream
        // holds, as a read from it replays everything.
        let from = cursor.map_or("$", |cursor| {
            if order(cursor).is_some() {
                cursor
            } else {
                START
            }
        });
        let reply: Option<StreamReadReply> = redis::cmd("XREAD")
            .arg("COUNT")
            .arg(1)
            .arg("BLOCK")
            .arg(u64::try_from(block.as_millis()).unwrap_or(u64::MAX))
            .arg("STREAMS")
            .arg(self.stream_key(name))
            .arg(from)
            .query_async(&mut connection)
            .await?;
        Ok(reply.is_some_and(|reply| !reply.keys.is_empty()))
    }

    async fn source_position(&self, source: &str) -> Result<Option<String>, BoxError> {
        let mut connection = self.connection.clone();
        let position = redis::cmd("GET")
            .arg(self.position_key(source))
            .query_async(&mut connection)
            .await?;
        Ok(position)
    }

    async fn save_source_position(&self, source: &str, position: &str) -> Result<(), BoxError> {
        let mut connection = self.connection.clone();
        redis::cmd("SET")
            .arg(self.position_key(source))
            .arg(position)
            .query_async::<()>(&mut connection)
            .await?;
        Ok(())
    }

    async fn hold_source(
        &self,
        source: &str,
        holder: &str,
        ttl: Duration,
    ) -> Result<bool, BoxError> {
        let key = self.lease_key(source);
        let milliseconds = u64::try_from(ttl.as_millis()).unwrap_or(u64::MAX).max(1);
        let mut connection = self.connection.clone();
        let taken: Option<String> = redis::cmd("SET")
            .arg(&key)
            .arg(holder)
            .arg("NX")
            .arg("PX")
            .arg(milliseconds)
            .query_async(&mut connection)
            .await?;
        if taken.is_some() {
            return Ok(true);
        }
        let current: Option<String> = redis::cmd("GET")
            .arg(&key)
            .query_async(&mut connection)
            .await?;
        if current.as_deref() != Some(holder) {
            return Ok(false);
        }
        // Renewing: the lease could lapse and be taken between the read and
        // this write, so two replicas can briefly both run a source.  The
        // other one sees the lease is not its own on its next renewal and
        // stops; clients drop the repeated events by their IDs.
        redis::cmd("SET")
            .arg(&key)
            .arg(holder)
            .arg("PX")
            .arg(milliseconds)
            .query_async::<()>(&mut connection)
            .await?;
        Ok(true)
    }
}

#[cfg(test)]
mod tests;
