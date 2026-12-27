//! A task's record, a hash in the docket's Redis beside docket's own keys.
//!
//! docket runs each leg of a task and keeps its run state; the record keeps
//! what spans the legs: the call, the request it came in, the leg that is
//! current, its input requests and answers, and how it ended.  Every
//! change goes through one script that writes only when the record's
//! version is the one the writer read, so two replicas that change a task
//! at once cannot both win.

use std::{collections::BTreeMap, sync::LazyLock, time::Duration};

use docket::Docket;
use fastmcp::{ProtocolError, RequestSnapshot, protocol::JsonObject};
use redis::AsyncCommands;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids;

mod slots;

/// Polls refresh the record TTL, but the gap between committing a leg
/// and submitting it to docket must still have a deadline.
pub(crate) fn submitting(updated: i64) -> bool {
    ids::now_micros().saturating_sub(updated) < 5_000_000
}

/// How many times [`Store::change`] tries again when another change wins
/// the race to a record.
const ATTEMPTS: usize = 32;

/// Writes fields of a record whose version is still `ARGV[1]`, bumps the
/// version, and keeps the record for `ARGV[2]` milliseconds more.
static WRITE: LazyLock<redis::Script> = LazyLock::new(|| {
    redis::Script::new(
        r"
local unpack = unpack or table.unpack
if redis.call('HGET', KEYS[1], 'version') ~= ARGV[1] then return 0 end
redis.call('HSET', KEYS[1], unpack(ARGV, 3))
local state = redis.call('HGET', KEYS[1], 'state')
if state == 'running' then
  local base = redis.call('HGET', KEYS[1], 'base')
  local leg = redis.call('HGET', KEYS[1], 'leg')
  local updated = redis.call('HGET', KEYS[1], 'updated')
  if leg ~= '1' then base = base .. '#leg' .. leg end
  redis.call('HSET', KEYS[2], KEYS[1], updated .. ':' .. base)
else
  redis.call('HSET', KEYS[2], KEYS[1], '')
end
redis.call('HINCRBY', KEYS[1], 'version', 1)
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1
",
    )
});

/// The state of a task's current leg.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum LegState {
    /// Waiting for a worker, or running.
    Running,
    /// Ended by asking for input.
    Parked,
    /// Ended with a result or an error.
    Done,
}

impl LegState {
    pub(crate) fn as_str(self) -> &'static str {
        match self {
            Self::Running => "running",
            Self::Parked => "parked",
            Self::Done => "done",
        }
    }
}

/// How a leg ended for good: with the call's result, or with a JSON-RPC
/// error.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum Outcome {
    Result(JsonObject),
    Error(JsonObject),
}

/// A task's record as it was read.
#[derive(Clone, Debug)]
pub(crate) struct Record {
    pub(crate) key: String,
    pub(crate) version: String,
    pub(crate) id: String,
    pub(crate) name: String,
    pub(crate) created: i64,
    pub(crate) updated: i64,
    pub(crate) poll_ms: u64,
    pub(crate) leg: u64,
    pub(crate) base: String,
    pub(crate) arguments: Option<JsonObject>,
    pub(crate) snapshot: RequestSnapshot,
    pub(crate) tool_version: Option<String>,
    pub(crate) cancelled: bool,
    pub(crate) state: LegState,
    pub(crate) outcome: Option<Outcome>,
    /// The parked leg's outstanding requests, by the key the client
    /// answers under.
    pub(crate) requests: BTreeMap<String, Value>,
    /// The tool's own key for each outstanding request.
    pub(crate) tool_keys: BTreeMap<String, String>,
    /// The answers so far, by the tool's key.
    pub(crate) answers: BTreeMap<String, Value>,
    pub(crate) request_state: Option<String>,
}

impl Record {
    /// The docket key of the current leg: the base key for the first, and
    /// `#leg{n}` after it for the others, as Python `FastMCP` keys them.
    pub(crate) fn leg_key(&self) -> String {
        leg_key(&self.base, self.leg)
    }

    /// Whether the task has ended: its leg ended for good, or it was
    /// cancelled.
    pub(crate) fn ended(&self) -> bool {
        self.cancelled || self.state == LegState::Done
    }

    fn parse(key: String, mut hash: BTreeMap<String, String>) -> Option<Self> {
        let mut take = |field: &str| hash.remove(field).unwrap_or_default();
        let json = |text: String| Some(text).filter(|text| !text.is_empty());
        let state = match take("state").as_str() {
            "running" => LegState::Running,
            "parked" => LegState::Parked,
            "done" => LegState::Done,
            _ => return None,
        };
        Some(Self {
            key,
            version: take("version"),
            id: take("id"),
            name: take("name"),
            tool_version: json(take("tool_version")),
            created: take("created").parse().ok()?,
            updated: take("updated").parse().ok()?,
            poll_ms: take("poll").parse().ok()?,
            leg: take("leg").parse().ok()?,
            base: take("base"),
            arguments: decode(json(take("arguments"))).ok()?,
            snapshot: serde_json::from_str(&take("snapshot")).ok()?,
            cancelled: !take("cancelled").is_empty(),
            state,
            outcome: decode(json(take("outcome"))).ok()?,
            requests: decode(json(take("requests"))).ok()?.unwrap_or_default(),
            tool_keys: decode(json(take("keys"))).ok()?.unwrap_or_default(),
            answers: decode(json(take("answers"))).ok()?.unwrap_or_default(),
            request_state: json(take("request_state")),
        })
    }
}

/// An absent field is empty. A malformed field fails the entire read.
fn decode<T: serde::de::DeserializeOwned>(text: Option<String>) -> serde_json::Result<Option<T>> {
    text.map(|value| serde_json::from_str(&value)).transpose()
}

/// The docket key of leg `leg` of the task whose first leg is `base`.
pub(crate) fn leg_key(base: &str, leg: u64) -> String {
    if leg <= 1 {
        base.to_owned()
    } else {
        format!("{base}#leg{leg}")
    }
}

/// A field's value as the record stores it: JSON text, or the empty
/// string for none.
pub(crate) fn json_field<T: Serialize>(value: Option<&T>) -> String {
    value
        .and_then(|value| serde_json::to_string(value).ok())
        .unwrap_or_default()
}

/// Which limit refused a new task, and how many tasks the server or the
/// caller holds.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum Refused {
    Server(u64),
    Caller(u64),
}

/// How much work docket still has for a leg.
pub(crate) enum Run {
    Active(docket::Execution),
    Terminal,
    Missing,
}

/// The records of one tasks extension, in its docket's Redis.
#[derive(Clone, Debug)]
pub(crate) struct Store {
    pub(crate) docket: Docket,
    pub(crate) ttl: Duration,
    pub(crate) max_tasks: u64,
    pub(crate) max_per_caller: u64,
}

impl Store {
    pub(crate) async fn run(&self, key: &str) -> Result<Run, ProtocolError> {
        let Some(execution) = self.docket.execution(key).await.map_err(store_failed)? else {
            return Ok(Run::Missing);
        };
        let status = execution.status().await.map_err(store_failed)?;
        Ok(match status {
            Some(status) if status.state.is_terminal() => Run::Terminal,
            Some(_) => Run::Active(execution),
            None => Run::Missing,
        })
    }

    fn prefix(&self) -> String {
        format!("{}:fastmcp:task", self.docket.name())
    }

    /// The key of task `id`'s record in `keyspace`, as Python `FastMCP`
    /// keys its metadata: `{docket}:fastmcp:task:{keyspace}:{id}`.
    pub(crate) fn record_key(&self, keyspace: &str, id: &str) -> String {
        format!("{}:{keyspace}:{id}", self.prefix())
    }

    fn ttl_ms(&self) -> u64 {
        u64::try_from(self.ttl.as_millis()).unwrap_or(u64::MAX)
    }

    /// The record at `key`, or `None` when there is none, because it never
    /// existed or it expired.  Reading it keeps it for the time to live
    /// again, so a task that a client polls does not expire while it runs.
    pub(crate) async fn read(&self, key: &str) -> Result<Option<Record>, ProtocolError> {
        let mut redis = self.redis().await?;
        let hash: BTreeMap<String, String> = redis.hgetall(key).await.map_err(store_failed)?;
        if hash.is_empty() {
            return Ok(None);
        }
        let _: bool = redis
            .pexpire(key, i64::try_from(self.ttl_ms()).unwrap_or(i64::MAX))
            .await
            .map_err(store_failed)?;
        Record::parse(key.to_owned(), hash)
            .map(Some)
            .ok_or_else(|| store_failed("a task's record does not decode"))
    }

    /// Changes the record at `key` with the fields `decide` returns for it,
    /// or leaves it when `decide` returns `None`.  When another change wins
    /// the race to the record, it reads the record again and decides again,
    /// up to 32 times.  It returns the record as `decide` last read it, and
    /// whether it wrote, or `None` when there is no record.
    pub(crate) async fn change(
        &self,
        key: &str,
        mut decide: impl FnMut(&Record) -> Option<Vec<(&'static str, String)>>,
    ) -> Result<Option<(Record, bool)>, ProtocolError> {
        for _ in 0..ATTEMPTS {
            let Some(record) = self.read(key).await? else {
                return Ok(None);
            };
            let Some(mut fields) = decide(&record) else {
                return Ok(Some((record, false)));
            };
            fields.push(("updated", ids::now_micros().to_string()));
            if self.write(&record, &fields).await? {
                return Ok(Some((record, true)));
            }
        }
        Err(ProtocolError::internal(
            "The background task kept changing while this request ran; try again.",
        ))
    }

    /// Writes `fields` to `record` if no one has changed it since it was
    /// read, and reports whether it did.
    async fn write(
        &self,
        record: &Record,
        fields: &[(&str, String)],
    ) -> Result<bool, ProtocolError> {
        let mut redis = self.redis().await?;
        let mut invocation = WRITE.prepare_invoke();
        invocation
            .key(&record.key)
            .key(self.slots())
            .arg(&record.version)
            .arg(self.ttl_ms());
        for (field, value) in fields {
            invocation.arg(*field).arg(value);
        }
        let written: i64 = invocation
            .invoke_async(&mut redis)
            .await
            .map_err(store_failed)?;
        Ok(written == 1)
    }

    async fn redis(&self) -> Result<docket::RedisConnection, ProtocolError> {
        self.docket.redis().await.map_err(store_failed)
    }
}

/// The error for a store that failed, which fails the request closed.  The
/// cause is logged outside the request's span, which telemetry exports.
pub(crate) fn store_failed(error: impl std::fmt::Display) -> ProtocolError {
    tracing::warn!(parent: None, %error, "the tasks extension's store failed");
    ProtocolError::internal("The background task store failed; try again.")
}

#[cfg(test)]
mod tests;
