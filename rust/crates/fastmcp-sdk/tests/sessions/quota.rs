//! A store with a controlled delay or failure between quota and state writes.
use super::request;
use fastmcp::{
    Context, FastMCP,
    protocol::JsonObject,
    sessions::SessionError,
    store::{AnyStore, ManualClock, MemoryStore, Store, StoreError, Ttl},
};
use serde_json::json;
use std::sync::{
    Arc,
    atomic::{AtomicBool, Ordering},
};
use std::time::{Duration, UNIX_EPOCH};
use tokio::sync::Notify;

const INDEX: &str = "fastmcp_session_index";
const TTL: Duration = Duration::from_secs(10);

#[derive(Clone)]
struct TimedStore {
    inner: AnyStore,
    clock: ManualClock,
    expire_on_read: Arc<AtomicBool>,
    pause: Arc<AtomicBool>,
    pending: Arc<Notify>,
    resume: Arc<Notify>,
    slow: Arc<AtomicBool>,
    fail_cleanup: Arc<AtomicBool>,
    fail_reservation: Arc<AtomicBool>,
    fail_write: Arc<AtomicBool>,
}

impl TimedStore {
    fn caller() -> (Self, Context) {
        let clock = ManualClock::new(UNIX_EPOCH);
        let store = Self {
            inner: AnyStore::new(MemoryStore::new().with_clock(clock.clone())),
            clock,
            expire_on_read: Arc::default(),
            pause: Arc::default(),
            pending: Arc::default(),
            resume: Arc::default(),
            slow: Arc::default(),
            fail_cleanup: Arc::default(),
            fail_reservation: Arc::default(),
            fail_write: Arc::default(),
        };
        let s = FastMCP::new("s")
            .session_store(store.clone())
            .session_ttl(TTL)
            .max_caller_sessions(1);
        (store, request(&s, None))
    }
}

impl Store for TimedStore {
    async fn get(&self, c: &str, k: &str) -> Result<Option<JsonObject>, StoreError> {
        let result = self.inner.get(c, k).await;
        if c != INDEX && self.expire_on_read.swap(false, Ordering::SeqCst) {
            self.clock.advance(TTL);
        }
        result
    }
    async fn delete(&self, c: &str, k: &str) -> Result<bool, StoreError> {
        self.inner.delete(c, k).await
    }
    async fn put(&self, c: &str, k: &str, v: JsonObject, ttl: Ttl) -> Result<(), StoreError> {
        if c == INDEX
            && (self.fail_reservation.swap(false, Ordering::SeqCst)
                || (ttl != Ttl::Never && self.fail_cleanup.swap(false, Ordering::SeqCst)))
        {
            return Err(StoreError::InvalidTtl);
        }
        if c != INDEX && self.fail_write.swap(false, Ordering::SeqCst) {
            return Err(StoreError::InvalidTtl);
        }
        self.inner.put(c, k, v, ttl).await?;
        if c == INDEX && self.slow.swap(false, Ordering::SeqCst) {
            self.clock.advance(Duration::from_secs(1));
        }
        Ok(())
    }
    async fn put_if_present(
        &self,
        c: &str,
        k: &str,
        v: JsonObject,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        if c != INDEX && self.fail_write.swap(false, Ordering::SeqCst) {
            return Err(StoreError::InvalidTtl);
        }
        if self.pause.swap(false, Ordering::SeqCst) {
            self.pending.notify_one();
            self.resume.notified().await;
        }
        self.inner.put_if_present(c, k, v, ttl).await
    }
    async fn put_if_absent(
        &self,
        c: &str,
        k: &str,
        v: JsonObject,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.inner.put_if_absent(c, k, v, ttl).await
    }
}

#[tokio::test]
async fn a_slow_creation_does_not_outlive_the_quota_index() {
    let (store, ctx) = TimedStore::caller();
    store.slow.store(true, Ordering::SeqCst);
    let id = ctx.create_session().await.unwrap();
    store.clock.advance(Duration::from_secs(9));
    ctx.get_session(&id).await.unwrap();
    assert_eq!(
        ctx.create_session().await,
        Err(SessionError::TooManySessions)
    );
    store.clock.advance(Duration::from_secs(1));
    assert!(store.get(INDEX, "anon").await.unwrap().is_none());
    ctx.create_session().await.unwrap();
}

#[tokio::test]
async fn a_slow_edit_does_not_outlive_the_quota_index() {
    let (store, ctx) = TimedStore::caller();
    let id = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&id).await.unwrap();
    store.slow.store(true, Ordering::SeqCst);
    session.set("x", json!(1)).await.unwrap();
    store.clock.advance(Duration::from_secs(9));
    assert_eq!(session.get("x").await.unwrap(), Some(json!(1)));
    assert_eq!(
        ctx.create_session().await,
        Err(SessionError::TooManySessions)
    );
}

#[tokio::test]
async fn an_ended_handle_does_not_compete_with_its_replacement() {
    let (store, ctx) = TimedStore::caller();
    let first = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&first).await.unwrap();
    session.end().await.unwrap();
    let replacement = ctx.create_session().await.unwrap();
    assert_eq!(
        session.set("x", json!(1)).await,
        Err(SessionError::InvalidSession)
    );
    assert_eq!(
        store.get(INDEX, "anon").await.unwrap().unwrap()["ids"],
        json!([replacement])
    );
}

#[tokio::test]
async fn failed_mutations_do_not_consume_the_slot_or_overwrite_a_live_session() {
    let (store, ctx) = TimedStore::caller();
    store.fail_reservation.store(true, Ordering::SeqCst);
    assert_eq!(ctx.create_session().await, Err(SessionError::Storage));
    store.fail_write.store(true, Ordering::SeqCst);
    assert_eq!(ctx.create_session().await, Err(SessionError::Storage));
    let id = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&id).await.unwrap();
    store.fail_write.store(true, Ordering::SeqCst);
    assert_eq!(session.set("x", json!(1)).await, Err(SessionError::Storage));
    assert!(session.get("x").await.unwrap().is_none());
    assert_eq!(
        ctx.create_session().await,
        Err(SessionError::TooManySessions)
    );
}

#[tokio::test]
async fn failed_expiry_cleanup_keeps_the_committed_session_counted() {
    let (store, ctx) = TimedStore::caller();
    store.fail_cleanup.store(true, Ordering::SeqCst);
    let id = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&id).await.unwrap();
    store.fail_cleanup.store(true, Ordering::SeqCst);
    session.set("x", json!(1)).await.unwrap();
    assert_eq!(session.get("x").await.unwrap(), Some(json!(1)));
    assert_eq!(
        ctx.create_session().await,
        Err(SessionError::TooManySessions)
    );
    store.clock.advance(TTL);
    ctx.create_session().await.unwrap();
}

#[tokio::test]
async fn expiry_during_a_save_still_wins() {
    let (store, ctx) = TimedStore::caller();
    let first = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&first).await.unwrap();
    store.clock.advance(Duration::from_secs(9));
    store.slow.store(true, Ordering::SeqCst);
    assert_eq!(
        session.set("x", json!(1)).await,
        Err(SessionError::InvalidSession)
    );
    assert!(matches!(
        ctx.get_session(&first).await,
        Err(SessionError::InvalidSession)
    ));
    ctx.create_session().await.unwrap();
}

#[tokio::test]
async fn corrupt_index_cannot_bypass_the_session_limit() {
    let (store, ctx) = TimedStore::caller();
    ctx.create_session().await.unwrap();
    store
        .inner
        .put(INDEX, "anon", JsonObject::new(), Ttl::Never)
        .await
        .unwrap();
    assert_eq!(ctx.create_session().await, Err(SessionError::Storage));
}

#[tokio::test]
async fn an_ended_handle_does_not_read_a_broken_index() {
    let (store, ctx) = TimedStore::caller();
    let first = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&first).await.unwrap();
    session.end().await.unwrap();
    store
        .inner
        .put(INDEX, "anon", JsonObject::new(), Ttl::Never)
        .await
        .unwrap();
    assert_eq!(
        session.set("x", json!(1)).await,
        Err(SessionError::InvalidSession)
    );
    assert_eq!(session.delete("x").await, Err(SessionError::InvalidSession));
}

#[tokio::test]
async fn simultaneous_expiry_of_the_session_and_index_never_reinstalls_either() {
    let (store, ctx) = TimedStore::caller();
    let first = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&first).await.unwrap();
    store.expire_on_read.store(true, Ordering::SeqCst);
    assert_eq!(
        session.set("x", json!(1)).await,
        Err(SessionError::InvalidSession)
    );
    assert!(store.get(INDEX, "anon").await.unwrap().is_none());
}

#[tokio::test]
async fn a_late_writer_preserves_the_slot_claimed_by_a_second_replica() {
    let (store, ctx) = TimedStore::caller();
    let other = FastMCP::new("replica")
        .session_store(store.inner.clone())
        .session_ttl(TTL)
        .max_caller_sessions(1);
    let replica = request(&other, None);
    let first = ctx.create_session().await.unwrap();
    let session = ctx.get_session(&first).await.unwrap();
    store.pause.store(true, Ordering::SeqCst);
    let replace = async {
        store.pending.notified().await;
        replica.end_session(&first).await.unwrap();
        let second = replica.create_session().await.unwrap();
        store.resume.notify_one();
        second
    };
    let (write, second) = tokio::time::timeout(Duration::from_secs(3), async {
        tokio::join!(session.set("x", json!(1)), replace)
    })
    .await
    .unwrap();
    assert_eq!(write, Err(SessionError::InvalidSession));
    assert_eq!(
        store.get(INDEX, "anon").await.unwrap().unwrap()["ids"],
        json!([second])
    );
    assert_eq!(
        ctx.create_session().await,
        Err(SessionError::TooManySessions)
    );
}
