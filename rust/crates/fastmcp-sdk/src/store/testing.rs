//! Checks that a [`Store`] implementation behaves as [`super`] describes.
//! Every store in this workspace runs them, and so can a store written
//! outside it:
//!
//! ```rust
//! use fastmcp::store::{MemoryStore, testing::check_store};
//!
//! #[tokio::main]
//! async fn main() {
//!     check_store(|clock| MemoryStore::new().with_clock(clock)).await;
//! }
//! ```
//!
//! Each check opens a store with `open`, passing a [`ManualClock`] that the
//! check moves forward to expire entries, so a store passes only if it
//! decides expiry by its clock.  Each check uses collection names of its
//! own, so stores that share a backend, such as one Redis database, can
//! run the checks at the same time.  Run them on a multi-threaded runtime,
//! `#[tokio::test(flavor = "multi_thread")]`, so that the concurrent delete
//! check runs its deletes in parallel.
//!
//! This module needs the `testing` feature.

#![expect(
    clippy::unwrap_used,
    reason = "a check that fails panics, as a failed test does"
)]

use std::{
    sync::Arc,
    time::{Duration, SystemTime, UNIX_EPOCH},
};

use serde_json::{Map, Value, json};

use super::{ManualClock, Store, StoreError, Ttl};

/// How many tasks the concurrent delete and `put_if_absent` checks run.
const DELETERS: usize = 50;

/// Keys that a file store must sanitize, including two that sanitize to
/// the same characters and differ only in their hash, and one too long for
/// a file name.
fn awkward_keys() -> Vec<String> {
    let keys = [
        "https://claude.ai/oauth/claude-code-client-metadata",
        "../../etc/passwd",
        "a b",
        "a/b",
        "ключ",
        "",
        "S_looks_sanitized",
    ];
    let mut keys: Vec<String> = keys.map(str::to_owned).into();
    keys.push("long".repeat(100));
    keys
}

/// Runs every check against stores that `open` returns, and panics with a
/// message that names the first check that fails.
pub async fn check_store<S: Store>(open: impl Fn(ManualClock) -> S) {
    let checker = Checker { open: &open };
    checker.get_reports_a_missing_key().await;
    checker.put_then_get_returns_the_value().await;
    checker.put_replaces_the_value().await;
    checker.collections_are_separate().await;
    checker.delete_reports_whether_it_removed_the_key().await;
    checker.delete_reports_a_missing_key().await;
    checker.put_rejects_a_zero_ttl().await;
    checker.a_value_reads_back_before_it_expires().await;
    checker.an_expired_value_reads_as_missing().await;
    checker.delete_of_an_expired_value_reports_false().await;
    checker.delete_just_before_expiry_reports_true().await;
    checker.never_keeps_the_value().await;
    checker.awkward_names_are_distinct().await;
    checker.concurrent_deletes_have_one_winner().await;
    checker.put_if_present_updates_only_live_entries().await;
    checker.put_if_absent_stores_only_when_absent().await;
    checker.put_if_absent_rejects_a_zero_ttl().await;
    checker.put_if_absent_replaces_an_expired_value().await;
    checker.concurrent_put_if_absent_has_one_winner().await;
}

struct Checker<'a, F> {
    open: &'a F,
}

/// The time every check's clock starts at.
fn start() -> SystemTime {
    UNIX_EPOCH + Duration::from_hours(499_140)
}

/// A collection name that no other check or run uses.
fn collection(name: &str) -> String {
    format!("storetest_{name}_{:016x}", rand::random::<u64>())
}

fn object(value: Value) -> Map<String, Value> {
    serde_json::from_value(value).unwrap()
}

fn hours(n: u64) -> Ttl {
    Ttl::After(Duration::from_secs(n * 3600))
}

impl<S: Store, F: Fn(ManualClock) -> S> Checker<'_, F> {
    fn open(&self) -> (S, ManualClock) {
        let clock = ManualClock::new(start());
        ((self.open)(clock.clone()), clock)
    }

    async fn get_reports_a_missing_key(&self) {
        let (store, _) = self.open();
        let got = store.get(&collection("missing"), "k").await.unwrap();
        assert_eq!(got, None, "storetest: get found a key that was never put");
    }

    async fn put_then_get_returns_the_value(&self) {
        let (store, _) = self.open();
        let c = collection("put");
        let value = object(
            json!({"name": "ada", "n": [1, 2.5, null, true], "nested": {"ключ": "значение"}}),
        );
        store.put(&c, "k", value.clone(), Ttl::Never).await.unwrap();
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(got, Some(value), "storetest: get after put");
    }

    async fn put_replaces_the_value(&self) {
        let (store, _) = self.open();
        let c = collection("replace");
        store
            .put(&c, "k", object(json!({"v": 1})), Ttl::Never)
            .await
            .unwrap();
        store
            .put(&c, "k", object(json!({"v": 2})), hours(1))
            .await
            .unwrap();
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(
            got,
            Some(object(json!({"v": 2}))),
            "storetest: get after a second put"
        );
    }

    async fn collections_are_separate(&self) {
        let (store, _) = self.open();
        let (a, b) = (collection("a"), collection("b"));
        store
            .put(&a, "k", object(json!({"in": "a"})), Ttl::Never)
            .await
            .unwrap();
        store
            .put(&b, "k", object(json!({"in": "b"})), Ttl::Never)
            .await
            .unwrap();
        let got = (
            store.get(&a, "k").await.unwrap(),
            store.get(&b, "k").await.unwrap(),
        );
        let want = (
            Some(object(json!({"in": "a"}))),
            Some(object(json!({"in": "b"}))),
        );
        assert_eq!(got, want, "storetest: the same key in two collections");
    }

    async fn delete_reports_whether_it_removed_the_key(&self) {
        let (store, _) = self.open();
        let c = collection("delete");
        store.put(&c, "k", Map::new(), Ttl::Never).await.unwrap();
        let first = store.delete(&c, "k").await.unwrap();
        let second = store.delete(&c, "k").await.unwrap();
        let after = store.get(&c, "k").await.unwrap();
        assert_eq!(
            (first, second, after),
            (true, false, None),
            "storetest: two deletes, then a get"
        );
    }

    async fn delete_reports_a_missing_key(&self) {
        let (store, _) = self.open();
        let removed = store
            .delete(&collection("delete_missing"), "k")
            .await
            .unwrap();
        assert!(
            !removed,
            "storetest: delete of a key that was never put returned true"
        );
    }

    async fn put_rejects_a_zero_ttl(&self) {
        let (store, _) = self.open();
        let c = collection("zero_ttl");
        let result = store
            .put(&c, "k", Map::new(), Ttl::After(Duration::ZERO))
            .await;
        assert!(
            matches!(result, Err(StoreError::InvalidTtl)),
            "storetest: put with a zero TTL returned {result:?}"
        );
        assert_eq!(
            store.get(&c, "k").await.unwrap(),
            None,
            "storetest: put with a zero TTL stored a value"
        );
    }

    async fn a_value_reads_back_before_it_expires(&self) {
        let (store, clock) = self.open();
        let c = collection("ttl");
        store
            .put(&c, "k", object(json!({"v": 1})), hours(1))
            .await
            .unwrap();
        clock.advance(Duration::from_secs(3599));
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(
            got,
            Some(object(json!({"v": 1}))),
            "storetest: get of a value with a second left"
        );
    }

    async fn an_expired_value_reads_as_missing(&self) {
        let (store, clock) = self.open();
        let c = collection("expired");
        store.put(&c, "k", Map::new(), hours(1)).await.unwrap();
        clock.advance(Duration::from_secs(3600));
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(
            got, None,
            "storetest: get found a value whose TTL has passed"
        );
    }

    /// Uses a TTL under a second, which a store that rounds TTLs to whole
    /// seconds keeps for longer.
    async fn delete_of_an_expired_value_reports_false(&self) {
        let (store, clock) = self.open();
        let c = collection("expired_delete");
        let ttl = Ttl::After(Duration::from_millis(300));
        store.put(&c, "k", Map::new(), ttl).await.unwrap();
        clock.advance(Duration::from_millis(300));
        let removed = store.delete(&c, "k").await.unwrap();
        let after = store.get(&c, "k").await.unwrap();
        assert_eq!(
            (removed, after),
            (false, None),
            "storetest: delete, then get, of a value whose TTL has passed"
        );
    }

    async fn delete_just_before_expiry_reports_true(&self) {
        let (store, clock) = self.open();
        let c = collection("live_delete");
        store.put(&c, "k", Map::new(), hours(1)).await.unwrap();
        clock.advance(Duration::from_secs(3600) - Duration::from_millis(1));
        let removed = store.delete(&c, "k").await.unwrap();
        assert!(
            removed,
            "storetest: delete of a value with a millisecond left returned false"
        );
    }

    async fn never_keeps_the_value(&self) {
        let (store, clock) = self.open();
        let c = collection("never");
        store.put(&c, "k", Map::new(), Ttl::Never).await.unwrap();
        clock.advance(Duration::from_hours(100 * 365 * 24));
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(
            got,
            Some(Map::new()),
            "storetest: a value stored with Ttl::Never was gone a century later"
        );
    }

    async fn awkward_names_are_distinct(&self) {
        let (store, _) = self.open();
        let collections = [
            collection("plain"),
            collection("mcp-oauth-proxy-clients") + "/..",
        ];
        for c in &collections {
            for (i, key) in awkward_keys().iter().enumerate() {
                store
                    .put(c, key, object(json!({ "i": i })), Ttl::Never)
                    .await
                    .unwrap();
            }
        }
        for c in &collections {
            for (i, key) in awkward_keys().iter().enumerate() {
                let got = store.get(c, key).await.unwrap();
                assert_eq!(
                    got,
                    Some(object(json!({ "i": i }))),
                    "storetest: collection {c:?} key {key:?}"
                );
            }
        }
    }

    async fn concurrent_deletes_have_one_winner(&self) {
        let (store, _) = self.open();
        let store = Arc::new(store);
        let c = Arc::new(collection("race"));
        store.put(&c, "code", Map::new(), Ttl::Never).await.unwrap();
        let deletes: Vec<_> = (0..DELETERS)
            .map(|_| {
                let (store, c) = (Arc::clone(&store), Arc::clone(&c));
                tokio::spawn(async move { store.delete(&c, "code").await })
            })
            .collect();
        let mut wins = 0;
        for delete in deletes {
            wins += usize::from(delete.await.unwrap().unwrap());
        }
        assert_eq!(
            wins, 1,
            "storetest: concurrent deletes that returned true, of {DELETERS}"
        );
    }

    async fn put_if_present_updates_only_live_entries(&self) {
        let (store, clock) = self.open();
        let c = collection("put_if_present");
        assert!(
            !store
                .put_if_present(&c, "k", Map::new(), Ttl::Never)
                .await
                .unwrap()
        );
        store.put(&c, "k", Map::new(), Ttl::Never).await.unwrap();
        let value = object(json!({"v":2}));
        assert!(
            store
                .put_if_present(&c, "k", value.clone(), hours(1))
                .await
                .unwrap()
        );
        assert_eq!(store.get(&c, "k").await.unwrap(), Some(value));
        clock.advance(Duration::from_secs(3600));
        assert!(
            !store
                .put_if_present(&c, "k", Map::new(), Ttl::Never)
                .await
                .unwrap()
        );
        assert_eq!(store.get(&c, "k").await.unwrap(), None);
        store.put(&c, "k", Map::new(), Ttl::Never).await.unwrap();
        assert!(store.delete(&c, "k").await.unwrap());
        assert!(
            !store
                .put_if_present(&c, "k", Map::new(), Ttl::Never)
                .await
                .unwrap()
        );
        assert_eq!(store.get(&c, "k").await.unwrap(), None);
    }

    async fn put_if_absent_stores_only_when_absent(&self) {
        let (store, _) = self.open();
        let c = collection("put_if_absent");
        let first = store
            .put_if_absent(&c, "k", object(json!({"v": 1})), Ttl::Never)
            .await
            .unwrap();
        let second = store
            .put_if_absent(&c, "k", object(json!({"v": 2})), Ttl::Never)
            .await
            .unwrap();
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(
            (first, second, got),
            (true, false, Some(object(json!({"v": 1})))),
            "storetest: two put_if_absent calls, then a get"
        );
    }

    async fn put_if_absent_rejects_a_zero_ttl(&self) {
        let (store, _) = self.open();
        let c = collection("put_if_absent_zero_ttl");
        let result = store
            .put_if_absent(&c, "k", Map::new(), Ttl::After(Duration::ZERO))
            .await;
        assert!(
            matches!(result, Err(StoreError::InvalidTtl)),
            "storetest: put_if_absent with a zero TTL returned {result:?}"
        );
        assert_eq!(
            store.get(&c, "k").await.unwrap(),
            None,
            "storetest: put_if_absent with a zero TTL stored a value"
        );
    }

    /// Uses a TTL under a second, which a store that rounds TTLs to whole
    /// seconds keeps for longer.
    async fn put_if_absent_replaces_an_expired_value(&self) {
        let (store, clock) = self.open();
        let c = collection("put_if_absent_expired");
        let ttl = Ttl::After(Duration::from_millis(300));
        store
            .put(&c, "k", object(json!({"v": 1})), ttl)
            .await
            .unwrap();
        clock.advance(Duration::from_millis(300));
        let stored = store
            .put_if_absent(&c, "k", object(json!({"v": 2})), hours(1))
            .await
            .unwrap();
        let got = store.get(&c, "k").await.unwrap();
        assert_eq!(
            (stored, got),
            (true, Some(object(json!({"v": 2})))),
            "storetest: put_if_absent over an expired value, then a get"
        );
    }

    async fn concurrent_put_if_absent_has_one_winner(&self) {
        let (store, _) = self.open();
        let store = Arc::new(store);
        let c = Arc::new(collection("put_if_absent_race"));
        let puts: Vec<_> = (0..DELETERS)
            .map(|i| {
                let (store, c) = (Arc::clone(&store), Arc::clone(&c));
                tokio::spawn(async move {
                    store
                        .put_if_absent(&c, "jti", object(json!({ "i": i })), hours(1))
                        .await
                })
            })
            .collect();
        let mut wins = 0;
        for put in puts {
            wins += usize::from(put.await.unwrap().unwrap());
        }
        assert_eq!(
            wins, 1,
            "storetest: concurrent put_if_absent calls that returned true, of {DELETERS}"
        );
    }
}
