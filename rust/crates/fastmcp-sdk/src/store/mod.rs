//! The key-value store that a server keeps its own state in, such as OAuth
//! client registrations and tokens, and an in-memory implementation.
//!
//! A [`Store`] holds JSON objects under a collection and a key, each with a
//! time to live or none.  It is the Rust form of the py-key-value interface
//! that Python `FastMCP` uses: `get`, `put` with a [`Ttl`], and a `delete`
//! that reports whether this call removed a value that had not expired,
//! a `put_if_absent` that claims a key for one caller only, and a
//! `put_if_present` that only replaces a live entry. There is no way to list keys.
//!
//! [`MemoryStore`] keeps entries in this process.  Companion crates hold
//! the other backends: `fastmcp-sdk-store-file` keeps entries in a directory
//! tree, `fastmcp-sdk-store-redis` in Redis, and `fastmcp-sdk-store-encrypted`
//! wraps any store to encrypt each value with Fernet.  The file and Redis
//! stores write the [`Entry`] documents that Python's stores write, so
//! either language reads what the other wrote.
//!
//! [`AnyStore`] holds any store behind one type, and [`Collection`] reads
//! and writes values of one Rust type in one collection, as Python's
//! `PydanticAdapter` does.
//!
//! ```rust
//! use std::time::Duration;
//!
//! use fastmcp::store::{MemoryStore, Store, Ttl};
//! use serde_json::{Map, json};
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let store = MemoryStore::new();
//!     let mut code = Map::new();
//!     code.insert("client_id".into(), json!("app"));
//!     store.put("codes", "abc", code, Ttl::After(Duration::from_secs(300))).await?;
//!
//!     // Only one of several concurrent deletes sees true.
//!     assert!(store.delete("codes", "abc").await?);
//!     assert!(!store.delete("codes", "abc").await?);
//!
//!     // Only one of several concurrent put_if_absent calls sees true.
//!     let ttl = Ttl::After(Duration::from_secs(60));
//!     assert!(store.put_if_absent("jtis", "j1", Map::new(), ttl).await?);
//!     assert!(!store.put_if_absent("jtis", "j1", Map::new(), ttl).await?);
//!     Ok(())
//! }
//! ```

mod any;
mod clock;
mod collection;
mod entry;
mod error;
mod memory;
#[cfg(feature = "testing")]
pub mod testing;
mod time;

use serde_json::{Map, Value};

pub use any::AnyStore;
pub use clock::{Clock, ManualClock, SystemClock};
pub use collection::Collection;
pub use entry::{Entry, Ttl};
pub use error::StoreError;
pub use memory::MemoryStore;

/// Holds JSON objects under a collection and a key.  Implementations are
/// safe to share between tasks.
///
/// Methods that return a future are written as `async fn` in an
/// implementation.
pub trait Store: Send + Sync + 'static {
    /// Returns the value stored under `collection` and `key`, or `None` when
    /// there is none or it has expired.
    fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> impl Future<Output = Result<Option<Map<String, Value>>, StoreError>> + Send;

    /// Stores `value` under `collection` and `key`, replacing any value
    /// already there.  It expires after `ttl`; [`Ttl::Never`] keeps it until
    /// it is deleted.
    ///
    /// # Errors
    ///
    /// Returns [`StoreError::InvalidTtl`] for a TTL of zero, so a TTL
    /// computed from a deadline that has already passed fails instead of
    /// storing a value that expires at once, and for a TTL that ends after
    /// the year 9999, which Python cannot read.
    fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> impl Future<Output = Result<(), StoreError>> + Send;

    /// Removes the value under `collection` and `key`, and returns whether
    /// this call removed a value that had not expired.  When several callers
    /// delete the same key at once, at most one of them gets `true`, and
    /// only for a value that is still live, so a caller that gets `true`
    /// can treat the value as consumed, such as a single-use authorization
    /// code, without reading it first.
    fn delete(
        &self,
        collection: &str,
        key: &str,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send;

    /// Stores `value` as [`put`](Store::put) does, but only when no value
    /// that has not expired is under `collection` and `key`, and returns
    /// whether it stored it.  When several callers put the same key at
    /// once, at most one of them gets `true`, so a caller that gets `true`
    /// has claimed the key, such as an assertion ID that must be accepted
    /// once.  Python's stores have no such operation.
    ///
    /// # Errors
    ///
    /// Returns the errors [`put`](Store::put) returns, for the same values
    /// and TTLs.
    fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send;

    /// Atomically replaces a live entry and its TTL. Returns `false`
    /// when the key is missing or expired, so a late writer cannot
    /// recreate a deleted entry.
    ///
    /// # Errors
    ///
    /// Returns the errors [`put`](Self::put) returns.
    fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send;
}
