//! A key-value store for fastmcp-rs in Redis, in the layout Python
//! `FastMCP`'s Redis store uses, so either can read entries the other
//! wrote.
//!
//! A [`RedisStore`] keeps each entry under the Redis key
//! `<collection>::<key>`, as a JSON string in the document format that
//! [`Entry`] reads and writes, with the collection and key included.  An
//! entry with a time to live is written with `SETEX`, with the seconds
//! py-key-value computes: the whole seconds left until the document's
//! expiry time, at least one.  Gets and deletes go by the document's expiry
//! time, so an entry that Redis keeps a little past it, as it does for one
//! stored for less than a second, is still expired.
//!
//! Deletes use `GETDEL`, which needs Redis 6.2 or later.
//!
//! ```rust no_run
//! use fastmcp::store::{Store, Ttl};
//! use fastmcp_store_redis::RedisStore;
//! use serde_json::Map;
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let store = RedisStore::connect("redis://localhost:6379/0").await?;
//!     store.put("clients", "app", Map::new(), Ttl::Never).await?;
//!     Ok(())
//! }
//! ```

use std::sync::Arc;

use fastmcp::store::{Clock, Entry, Store, StoreError, SystemClock, Ttl};
use redis::{
    Cmd, RedisError,
    aio::{ConnectionLike, ConnectionManager},
};
use serde_json::{Map, Value};

/// A [`Store`] in a Redis database.  Replicas of a server that share the
/// database share its entries, and a delete is one `GETDEL`, so when
/// several replicas delete a key at once at most one gets `true`, and only
/// for an entry that had not expired.
///
/// It works over any redis-rs connection that clones, such as a
/// [`ConnectionManager`], which [`RedisStore::connect`] opens and which
/// reconnects after Redis drops it, or a
/// [`MultiplexedConnection`](redis::aio::MultiplexedConnection).  Build the
/// connection yourself for TLS, which needs one of redis-rs's TLS features,
/// or for a cluster, or to change the timeouts: a [`ConnectionManager`]
/// fails a command that gets no reply in 500 milliseconds by default, and
/// [`ConnectionManager::new_with_config`] takes others.
pub struct RedisStore<C = ConnectionManager> {
    connection: C,
    clock: Arc<dyn Clock>,
}

impl<C> std::fmt::Debug for RedisStore<C> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RedisStore").finish_non_exhaustive()
    }
}

impl RedisStore {
    /// Connects to the Redis database at `url`, such as
    /// `redis://localhost:6379/0`, with a [`ConnectionManager`].
    ///
    /// # Errors
    ///
    /// Returns [`StoreError::Backend`] when `url` is not a Redis URL or the
    /// server cannot be reached.
    pub async fn connect(url: &str) -> Result<Self, StoreError> {
        let client = redis::Client::open(url).map_err(backend)?;
        Ok(Self::new(
            ConnectionManager::new(client).await.map_err(backend)?,
        ))
    }
}

impl<C: ConnectionLike + Clone + Send + Sync + 'static> RedisStore<C> {
    /// A store over `connection`.
    pub fn new(connection: C) -> Self {
        Self {
            connection,
            clock: Arc::new(SystemClock),
        }
    }

    /// Reads the time from `clock` instead of the system clock.  Redis
    /// expires keys by its own clock, which `clock` does not move.
    #[must_use]
    pub fn with_clock(mut self, clock: impl Clock) -> Self {
        self.clock = Arc::new(clock);
        self
    }

    async fn query<T: redis::FromRedisValue>(&self, command: &Cmd) -> Result<T, StoreError> {
        command
            .query_async(&mut self.connection.clone())
            .await
            .map_err(backend)
    }

    /// Whether `data` is an entry document that has not expired, and its
    /// value when it is.  A value that is not an entry document reads as
    /// missing, as it does in Python.
    fn live(&self, data: Option<Vec<u8>>) -> Option<Map<String, Value>> {
        let entry = Entry::from_document(&data?).ok()?;
        (!entry.is_expired(self.clock.now())).then_some(entry.value)
    }
}

fn backend(error: RedisError) -> StoreError {
    StoreError::Backend(Box::new(error))
}

/// py-key-value's compound key.
fn redis_key(collection: &str, key: &str) -> String {
    format!("{collection}::{key}")
}

impl<C: ConnectionLike + Clone + Send + Sync + 'static> Store for RedisStore<C> {
    async fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        let data = self.query(&Cmd::get(redis_key(collection, key))).await?;
        Ok(self.live(data))
    }

    async fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        let mut entry = Entry::new(value, ttl, self.clock.now())?;
        entry.collection = Some(collection.to_owned());
        entry.key = Some(key.to_owned());
        let (redis_key, document) = (redis_key(collection, key), entry.to_document());
        let command = match entry.expires_at {
            // py-key-value measures the time left after it builds the
            // entry and truncates it to whole seconds, with a floor of one,
            // so a TTL of a minute is usually written as 59 seconds.
            Some(expires_at) => {
                let left = expires_at
                    .duration_since(self.clock.now())
                    .unwrap_or_default();
                Cmd::set_ex(redis_key, document, left.as_secs().max(1))
            }
            None => Cmd::set(redis_key, document),
        };
        self.query::<()>(&command).await
    }

    /// Removes the Redis key for `collection` and `key`.  `GETDEL` returns
    /// the value to one caller only, which then checks the document's
    /// expiry time.  Python's Redis store returns true whenever `DEL`
    /// removes the key, so the two differ for a key that Redis still holds
    /// after its document has expired, as it does for a value set for less
    /// than a second.  A value that is not an entry document is removed and
    /// counts as expired.
    ///
    /// When the reply does not arrive, as when the connection's response
    /// timeout passes, the delete is an error even if Redis ran `GETDEL`, so
    /// a single-use value such as an authorization code can be gone with no
    /// caller having seen `true`.  It is never seen twice.
    async fn delete(&self, collection: &str, key: &str) -> Result<bool, StoreError> {
        let data = self
            .query(&Cmd::get_del(redis_key(collection, key)))
            .await?;
        Ok(self.live(data).is_some())
    }
}
