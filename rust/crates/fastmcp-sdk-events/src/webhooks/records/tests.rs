use std::{
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::UNIX_EPOCH,
};

use fastmcp::{
    AccessToken,
    protocol::JsonObject,
    store::{Store, StoreError, Ttl},
};

use super::{Subscription, Webhooks, identity_of};

#[test]
fn a_subscription_recovers_the_caller_without_storing_its_bearer_token() {
    let mut caller = AccessToken::new("bearer-secret", "client", vec!["read".to_owned()]);
    caller.subject = Some("alice".to_owned());
    caller.claims = serde_json::from_value(serde_json::json!({
        "iss": "issuer",
        "nested": [{"scope": "read", "refresh_token": "another-secret"}, "Bearer bearer-secret"],
        "client_secret": "application-key"
    }))
    .unwrap();
    let expected = serde_json::json!({
        "iss": "issuer",
        "nested": [{"scope": "read", "refresh_token": "<redacted>"}, "<redacted>"],
        "client_secret": "<redacted>"
    });
    let subscription = Subscription {
        id: "sub".to_owned(),
        principal: "client".to_owned(),
        identity: identity_of(&caller),
        url: "https://example.com/hook".to_owned(),
        name: "event".to_owned(),
        arguments: JsonObject::new(),
        secret: "secret".to_owned(),
        refresh_before: UNIX_EPOCH,
    };

    assert!(!subscription.identity.contains_key("token"));
    assert_eq!(subscription.identity["claims"], expected);
    let recovered = subscription.token().unwrap();
    assert_eq!(serde_json::Value::Object(recovered.claims), expected);
    assert_eq!(
        (recovered.token, recovered.client_id, recovered.subject),
        (String::new(), "client".to_owned(), Some("alice".to_owned()))
    );
}

#[derive(Clone, Debug, Default)]
struct LostIndexWrites(Arc<AtomicUsize>);

#[expect(
    clippy::unused_async_trait_impl,
    reason = "the store discards writes immediately"
)]
impl Store for LostIndexWrites {
    async fn get(&self, _: &str, _: &str) -> Result<Option<JsonObject>, StoreError> {
        Ok(None)
    }

    async fn put(&self, _: &str, _: &str, _: JsonObject, _: Ttl) -> Result<(), StoreError> {
        self.0.fetch_add(1, Ordering::SeqCst);
        Ok(())
    }

    async fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: JsonObject,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.put(collection, key, value, ttl).await?;
        Ok(true)
    }

    async fn put_if_present(
        &self,
        _: &str,
        _: &str,
        _: JsonObject,
        _: Ttl,
    ) -> Result<bool, StoreError> {
        Ok(false)
    }

    async fn delete(&self, _: &str, _: &str) -> Result<bool, StoreError> {
        Ok(false)
    }
}

#[tokio::test(start_paused = true)]
async fn a_lost_index_entry_is_retried_five_times() {
    let store = LostIndexWrites::default();
    assert!(
        !store
            .put_if_present("c", "k", JsonObject::new(), Ttl::Never)
            .await
            .unwrap()
    );
    let webhooks = Webhooks::new().store(store.clone());
    assert!(
        webhooks
            .add_to_index("index-event", "sub", f64::MAX)
            .await
            .is_err()
    );
    assert_eq!(store.0.load(Ordering::SeqCst), 5);
}

#[tokio::test]
async fn a_late_release_cannot_erase_another_senders_claim() {
    use fastmcp::store::{AnyStore, ManualClock, MemoryStore};
    use std::time::Duration;

    let clock = ManualClock::new(UNIX_EPOCH);
    let store = AnyStore::new(MemoryStore::new().with_clock(clock.clone()));
    let replica = || {
        Webhooks::new()
            .store(store.clone())
            .clock(clock.clone())
            .timeout(Duration::from_secs(2))
            .send_interval(Duration::from_secs(1))
    };
    let first = replica();
    let second = replica();
    assert!(first.claim("s").await.unwrap());
    clock.advance(Duration::from_secs(6));
    assert!(!second.claim("s").await.unwrap());
    clock.advance(Duration::from_secs(2));
    assert!(second.claim("s").await.unwrap());

    first.release("s").await.unwrap();
    assert!(!first.claim("s").await.unwrap());
}

#[tokio::test]
async fn progress_with_an_invalid_retry_timestamp_is_refused() {
    let webhooks = Webhooks::new();
    let invalid = serde_json::json!({"next_attempt_at": "invalid"});
    webhooks
        .put("progress-sub", &invalid, std::time::Duration::from_secs(60))
        .await
        .unwrap();
    assert!(webhooks.load_progress("sub").await.is_err());
}

#[tokio::test]
async fn a_subscription_with_an_invalid_deadline_is_refused() {
    let webhooks = Webhooks::new();
    let invalid = serde_json::json!({
        "id": "sub", "principal": "alice", "identity": {}, "url": "https://example.org",
        "name": "commit", "arguments": {}, "secret": "secret", "refresh_before": "tomorrow"
    });
    webhooks
        .put("sub-sub", &invalid, std::time::Duration::from_secs(60))
        .await
        .unwrap();
    let error = webhooks.load_subscription("sub").await.unwrap_err();
    assert!(error.to_string().contains("not an RFC 3339 time"));
}

#[tokio::test]
async fn refreshing_reports_each_gap_once() {
    let webhooks = Webhooks::new();
    let progress = super::Progress {
        truncated: true,
        ..super::Progress::default()
    };
    webhooks.save_progress("sub", &progress).await.unwrap();
    assert!(webhooks.keep_progress("sub").await.unwrap());
    assert!(!webhooks.keep_progress("sub").await.unwrap());
}

#[tokio::test]
async fn a_refresh_cannot_recreate_progress_removed_by_an_unsubscribe() {
    let webhooks = Webhooks::new();
    assert!(!webhooks.keep_progress("sub").await.unwrap());
    assert!(webhooks.load_progress("sub").await.unwrap().is_none());
}

#[tokio::test]
async fn even_the_same_sender_cannot_claim_twice_before_release() {
    let sender = Webhooks::new();
    assert!(sender.claim("s").await.unwrap());
    assert!(!sender.claim("s").await.unwrap());
    sender.release("s").await.unwrap();
    assert!(sender.claim("s").await.unwrap());
}
