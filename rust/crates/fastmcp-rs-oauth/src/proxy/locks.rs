//! A lock per grant, so that the requests one process serves refresh a
//! grant's upstream tokens once at a time.  The locks do not coordinate
//! replicas; a replica whose refresh fails because another rotated the
//! upstream refresh token reads the grant again.

use std::{
    collections::{BTreeMap, HashMap},
    sync::{Arc, Mutex, PoisonError},
};

use tokio::sync::{Mutex as AsyncMutex, OwnedMutexGuard};

/// How many grants' locks a process keeps; past it, the least recently used
/// is dropped.  Python `FastMCP` keeps the same number.
const MAX_LOCKS: usize = 10_000;

/// The locks, by grant ID.
#[derive(Debug, Default)]
pub(crate) struct RefreshLocks {
    inner: Mutex<Locks>,
}

#[derive(Debug, Default)]
struct Locks {
    /// Each grant's lock and when it was last used.
    by_grant: HashMap<String, (Arc<AsyncMutex<()>>, u64)>,
    /// The grant IDs by when each was last used.
    by_use: BTreeMap<u64, String>,
    clock: u64,
}

impl RefreshLocks {
    /// Waits for the grant's lock.  Dropping the future, as a request that
    /// ends does, stops the wait; dropping the guard releases the lock.
    pub(crate) async fn lock(&self, grant_id: &str) -> OwnedMutexGuard<()> {
        let lock = self.get(grant_id);
        lock.lock_owned().await
    }

    fn get(&self, grant_id: &str) -> Arc<AsyncMutex<()>> {
        let mut locks = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        let locks = &mut *locks;
        locks.clock += 1;
        let used = locks.clock;
        let (lock, last) = locks
            .by_grant
            .entry(grant_id.to_owned())
            .or_insert_with(|| (Arc::default(), 0));
        locks.by_use.remove(last);
        *last = used;
        let lock = lock.clone();
        locks.by_use.insert(used, grant_id.to_owned());
        if locks.by_grant.len() > MAX_LOCKS
            && let Some((_, oldest)) = locks.by_use.pop_first()
        {
            locks.by_grant.remove(&oldest);
        }
        lock
    }

    #[cfg(test)]
    fn len(&self) -> usize {
        let locks = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        locks.by_grant.len()
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Arc;

    use super::{MAX_LOCKS, RefreshLocks};

    #[tokio::test]
    async fn the_least_recently_used_lock_is_dropped_past_the_limit() {
        let locks = RefreshLocks::default();
        let first = locks.get("first");
        for i in 0..MAX_LOCKS {
            locks.get(&i.to_string());
        }
        // "first" is now the least recently used, and the next grant
        // pushes it out, so it gets a new lock.
        locks.get("last");

        assert_eq!(
            (locks.len(), Arc::ptr_eq(&first, &locks.get("first"))),
            (MAX_LOCKS, false)
        );
    }

    #[tokio::test]
    async fn a_lock_in_use_is_kept() {
        let locks = RefreshLocks::default();
        let first = locks.get("g");
        assert!(Arc::ptr_eq(&first, &locks.get("g")));
    }

    #[tokio::test]
    async fn a_grant_is_locked_until_its_guard_drops() {
        let locks = RefreshLocks::default();
        let guard = locks.lock("g").await;
        let lock = locks.get("g");
        let held = lock.try_lock().is_err();
        drop(guard);
        assert_eq!((held, lock.try_lock().is_ok()), (true, true));
    }
}
