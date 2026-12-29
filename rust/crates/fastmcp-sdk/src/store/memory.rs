//! A store in this process's memory.

use std::{
    collections::HashMap,
    future::ready,
    sync::{Arc, Mutex, MutexGuard, PoisonError},
    time::SystemTime,
};

use serde_json::{Map, Value};

use super::{Clock, Entry, Store, StoreError, SystemClock, Ttl};

/// A [`Store`] that keeps entries in a map in this process.  It is the
/// store a server uses when it is given none, and what tests use.  Its
/// entries are lost when the process exits, and replicas of a server do
/// not share them.
#[derive(Debug)]
pub struct MemoryStore {
    clock: Arc<dyn Clock>,
    entries: Mutex<Entries>,
}

#[derive(Debug, Default)]
struct Entries {
    map: HashMap<(String, String), Entry>,
    /// The map size at which the next put sweeps out expired entries.
    /// Expired entries that nobody reads again would otherwise stay in the
    /// map forever.  Each sweep sets it to twice the size it leaves, so the
    /// cost of a put stays constant on average.
    sweep_at: usize,
}

impl Default for MemoryStore {
    fn default() -> Self {
        Self::new()
    }
}

impl MemoryStore {
    /// An empty store that reads the system clock.
    pub fn new() -> Self {
        Self {
            clock: Arc::new(SystemClock),
            entries: Mutex::default(),
        }
    }

    /// Reads the time from `clock` instead of the system clock.
    #[must_use]
    pub fn with_clock(mut self, clock: impl Clock) -> Self {
        self.clock = Arc::new(clock);
        self
    }

    fn entries(&self) -> MutexGuard<'_, Entries> {
        // A panic while the lock is held leaves the map whole: every
        // change to it is one insert or remove.
        self.entries.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

impl Entries {
    /// The entry under `key` unless it has expired, dropping it from the
    /// map when it has.
    fn live(&mut self, key: &(String, String), now: SystemTime) -> Option<&Entry> {
        if self.map.get(key)?.is_expired(now) {
            self.map.remove(key);
            return None;
        }
        self.map.get(key)
    }

    fn sweep(&mut self, now: SystemTime) {
        self.map.retain(|_, entry| !entry.is_expired(now));
        self.sweep_at = 2 * self.map.len();
    }
}

impl MemoryStore {
    fn get_now(&self, collection: &str, key: &str) -> Option<Map<String, Value>> {
        let now = self.clock.now();
        let key = (collection.to_owned(), key.to_owned());
        self.entries().live(&key, now).map(|e| e.value.clone())
    }

    fn put_now(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        let now = self.clock.now();
        let entry = Entry::new(value, ttl, now)?;
        let mut entries = self.entries();
        if entries.map.len() >= entries.sweep_at {
            entries.sweep(now);
        }
        entries
            .map
            .insert((collection.to_owned(), key.to_owned()), entry);
        Ok(())
    }

    fn put_if_now(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
        present: bool,
    ) -> Result<bool, StoreError> {
        let mut entries = self.entries();
        let now = self.clock.now();
        let entry = Entry::new(value, ttl, now)?;
        let key = (collection.to_owned(), key.to_owned());
        if entries.live(&key, now).is_some() != present {
            return Ok(false);
        }
        entries.map.insert(key, entry);
        Ok(true)
    }

    fn delete_now(&self, collection: &str, key: &str) -> bool {
        let now = self.clock.now();
        let key = (collection.to_owned(), key.to_owned());
        let mut entries = self.entries();
        let live = entries.live(&key, now).is_some();
        entries.map.remove(&key);
        live
    }
}

/// Each operation finishes before it returns its future, which is ready.
impl Store for MemoryStore {
    fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> impl Future<Output = Result<Option<Map<String, Value>>, StoreError>> + Send {
        ready(Ok(self.get_now(collection, key)))
    }

    fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> impl Future<Output = Result<(), StoreError>> + Send {
        ready(self.put_now(collection, key, value, ttl))
    }

    fn delete(
        &self,
        collection: &str,
        key: &str,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send {
        ready(Ok(self.delete_now(collection, key)))
    }

    fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send {
        ready(self.put_if_now(collection, key, value, ttl, false))
    }

    fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> impl Future<Output = Result<bool, StoreError>> + Send {
        ready(self.put_if_now(collection, key, value, ttl, true))
    }
}

#[cfg(test)]
mod tests {
    use std::time::{Duration, UNIX_EPOCH};

    use serde_json::Map;

    use super::MemoryStore;
    use crate::store::{ManualClock, Store, Ttl};

    #[tokio::test]
    async fn a_put_sweeps_out_expired_entries() {
        let clock = ManualClock::new(UNIX_EPOCH);
        let store = MemoryStore::new().with_clock(clock.clone());
        let ttl = Ttl::After(Duration::from_secs(1));
        store.put("c", "a", Map::new(), ttl).await.unwrap();
        store.put("c", "b", Map::new(), ttl).await.unwrap();
        clock.advance(Duration::from_secs(1));
        store.put("c", "d", Map::new(), Ttl::Never).await.unwrap();
        let entries = store.entries();
        assert_eq!((entries.map.len(), entries.sweep_at), (1, 0));
    }
}
