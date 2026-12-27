//! One reservation per task, from admission until both the record has
//! expired and the worker has drained the leg. A blocked worker can leave
//! work in the queue long after a record expires.

use std::sync::LazyLock;

use fastmcp::ProtocolError;
use futures::{StreamExt, TryStreamExt, stream};
use redis::AsyncCommands;

use super::{Refused, Run, Store, store_failed, submitting};

/// Both limits count the same reservations. A trailing colon separates
/// a caller's escaped keyspace from the task ID. Check docket only when
/// an expired record could be blocking admission.
static CREATE: LazyLock<redis::Script> = LazyLock::new(|| {
    redis::Script::new(
        r"
local unpack = unpack or table.unpack
local total, held, expired = 0, 0, {}
local prefix = ARGV[4]
local slots = redis.call('HGETALL', KEYS[1])
for i = 1, #slots, 2 do
  local member, slot = slots[i], slots[i+1]
  local count = true
  if redis.call('EXISTS', member) == 0 then
    if slot == '' then
      redis.call('HDEL', KEYS[1], member)
      count = false
    else
      table.insert(expired, {member, slot})
    end
  end
  if count then
    total = total + 1
    if string.sub(member, 1, #prefix) == prefix then held = held + 1 end
  end
end
if total >= tonumber(ARGV[1]) then return {'server', total, expired} end
if held >= tonumber(ARGV[2]) then return {'caller', held, expired} end
redis.call('HSET', KEYS[2], unpack(ARGV, 5))
redis.call('PEXPIRE', KEYS[2], ARGV[3])
local base = redis.call('HGET', KEYS[2], 'base')
local updated = redis.call('HGET', KEYS[2], 'updated')
local slot = base and updated .. ':' .. base or ''
redis.call('HSET', KEYS[1], KEYS[2], slot)
return {'ok', 0, {}}
",
    )
});

type Expired = Vec<(String, String)>;

impl Store {
    pub(super) fn slots(&self) -> String {
        format!("{}:slots", self.prefix())
    }

    /// Docket keeps a memory URL's store for the life of the process.
    /// After the private worker has stopped no next lifespan can use
    /// these reservations or the request credentials in these records.
    pub(crate) async fn clear_private(&self) -> Result<(), ProtocolError> {
        let mut redis = self.redis().await?;
        let _: usize = redis::Script::new(
            r"
local slots = redis.call('HGETALL', KEYS[1])
for i = 1, #slots, 2 do
  redis.call('DEL', slots[i])
end
return redis.call('DEL', KEYS[1])
",
        )
        .key(self.slots())
        .invoke_async(&mut redis)
        .await
        .map_err(store_failed)?;
        self.docket.clear().await.map_err(store_failed)?;
        Ok(())
    }

    /// Expired records cannot change legs or come back to life. Each
    /// has a random ID, so replicas can safely release the same slot.
    pub(crate) async fn create(
        &self,
        keyspace: &str,
        key: &str,
        fields: &[(&str, String)],
    ) -> Result<Option<Refused>, ProtocolError> {
        let (refused, expired) = self.reserve(keyspace, key, fields).await?;
        if expired.is_empty() {
            return Ok(refused);
        }
        let release: Vec<String> = stream::iter(expired)
            .map(|(member, slot)| async move {
                let (updated, key) = slot
                    .split_once(':')
                    .ok_or_else(|| store_failed("invalid task reservation"))?;
                let updated = updated.parse().map_err(store_failed)?;
                let free = match self.run(key).await? {
                    Run::Active(_) => false,
                    Run::Terminal => true,
                    Run::Missing => !submitting(updated),
                };
                Ok::<_, ProtocolError>(free.then_some(member))
            })
            .buffer_unordered(16)
            .try_filter_map(|member| std::future::ready(Ok(member)))
            .try_collect()
            .await?;
        if release.is_empty() {
            return Ok(refused);
        }
        let mut redis = self.redis().await?;
        let _: usize = redis
            .hdel(self.slots(), &release)
            .await
            .map_err(store_failed)?;
        Ok(self.reserve(keyspace, key, fields).await?.0)
    }

    async fn reserve(
        &self,
        keyspace: &str,
        key: &str,
        fields: &[(&str, String)],
    ) -> Result<(Option<Refused>, Expired), ProtocolError> {
        let mut redis = self.redis().await?;
        let mut invocation = CREATE.prepare_invoke();
        invocation
            .key(self.slots())
            .key(key)
            .arg(self.max_tasks)
            .arg(self.max_per_caller)
            .arg(self.ttl_ms())
            .arg(self.record_key(keyspace, ""));
        for (field, value) in fields {
            invocation.arg(*field).arg(value);
        }
        let (verdict, held, expired): (String, u64, Expired) = invocation
            .invoke_async(&mut redis)
            .await
            .map_err(store_failed)?;
        let refused = match verdict.as_str() {
            "server" => Some(Refused::Server(held)),
            "caller" => Some(Refused::Caller(held)),
            _ => None,
        };
        Ok((refused, expired))
    }
}
