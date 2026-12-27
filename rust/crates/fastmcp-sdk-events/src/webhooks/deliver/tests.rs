use std::{
    sync::Arc,
    time::{Duration, UNIX_EPOCH},
};

use fastmcp::store::ManualClock;
use rstest::rstest;

use super::{Failure, Progress, Senders, Webhooks};

#[test]
fn one_subscription_has_one_delivery_running() {
    let senders = Arc::new(Senders::default());
    let first = senders.start("one").unwrap();
    assert!(senders.start("one").is_none());
    assert!(senders.start("two").is_some());
    drop(first);
    assert!(senders.start("one").is_some());
}

#[test]
fn a_principal_has_four_delivery_places() {
    let senders = Arc::new(Senders::default());
    let places = [(); 4].map(|()| senders.admit("alice").unwrap());
    assert!(senders.admit("alice").is_none());
    assert!(senders.admit("bob").is_some());
    drop(places);
    assert!(senders.admit("alice").is_some());
}

#[test]
fn the_sender_has_sixty_four_places_in_all() {
    let senders = Senders::default();
    let places = senders.slots.try_acquire_many(64).unwrap();
    assert!(senders.slots.try_acquire().is_err());
    drop(places);
    assert!(senders.slots.try_acquire().is_ok());
}

#[rstest]
#[case::inside_the_window(600, true)]
#[case::past_the_window(601, false)]
fn a_failed_event_retries_only_within_the_window(#[case] age: u64, #[case] retry: bool) {
    let clock = ManualClock::new(UNIX_EPOCH + Duration::from_secs(age));
    let webhooks = Webhooks::new()
        .clock(clock)
        .retry_window(Duration::from_secs(600));
    let mut progress = Progress {
        failing: Some("event".to_owned()),
        failed_since: Some(UNIX_EPOCH),
        ..Progress::default()
    };
    let failure = Failure {
        category: "http_5xx",
        retry: true,
    };
    assert_eq!(webhooks.failed(&mut progress, "event", failure), retry);
}

#[test]
fn replaying_an_earlier_event_preserves_the_later_events_retry_window() {
    let mut progress = Progress {
        failing: Some("second".into()),
        failed_since: Some(UNIX_EPOCH),
        attempts: 3,
        last_error: Some("timeout".into()),
        ..Progress::default()
    };
    let now = UNIX_EPOCH + Duration::from_secs(10);
    progress.delivered("first", now);
    assert_eq!(progress.last_delivery_at, Some(now));
    assert_eq!(progress.failed_since, Some(UNIX_EPOCH));
    assert_eq!(progress.last_error.as_deref(), Some("timeout"));
    assert_eq!(progress.attempts, 3);
}

#[test]
fn a_successful_retry_clears_its_error_and_deadline() {
    let mut progress = Progress {
        failing: Some("event".into()),
        next_attempt_at: Some(UNIX_EPOCH),
        last_error: Some("timeout".into()),
        ..Progress::default()
    };
    progress.delivered("event", UNIX_EPOCH);
    assert_eq!(progress.last_delivery_at, Some(UNIX_EPOCH));
    assert!(progress.last_error.is_none());
    assert!(progress.next_attempt_at.is_none());
}

#[test]
fn a_permanent_rejection_clears_a_pending_retry() {
    let webhooks = Webhooks::new();
    let mut progress = Progress::default();
    let temporary = Failure {
        category: "http_5xx",
        retry: true,
    };
    let permanent = Failure {
        category: "http_4xx",
        retry: false,
    };
    assert!(webhooks.failed(&mut progress, "event", temporary));
    assert!(progress.next_attempt_at.is_some());

    assert!(!webhooks.failed(&mut progress, "event", permanent));
    assert!(progress.next_attempt_at.is_none());
    assert_eq!(progress.last_error.as_deref(), Some("http_4xx"));
    assert_eq!(progress.attempts, 0);
}

#[derive(serde::Serialize, serde::Deserialize, schemars::JsonSchema)]
struct Commit {
    revision: String,
}

async fn indexed_subscription(webhooks: &Webhooks, identity: fastmcp::protocol::JsonObject) {
    use crate::webhooks::records::{Subscription, event_index, subscription_key};
    let ttl = Duration::from_secs(60);
    let subscription = Subscription {
        id: "sub".into(),
        principal: "alice".into(),
        identity,
        url: "https://example.org/hook".into(),
        name: "commit".into(),
        arguments: fastmcp::protocol::JsonObject::new(),
        secret: crate::new_webhook_secret(),
        refresh_before: webhooks.now() + ttl,
    };
    webhooks
        .put(&subscription_key("sub"), &subscription, ttl)
        .await
        .unwrap();
    webhooks
        .add_to_index(&event_index("commit"), "sub", f64::MAX)
        .await
        .unwrap();
}

#[tokio::test(start_paused = true)]
async fn a_busy_subscription_or_principal_resumes_on_the_next_pass_with_a_free_place() {
    let webhooks = Webhooks::new().without_sender();
    let caller = fastmcp::AccessToken::new("token", "alice", []);
    indexed_subscription(&webhooks, crate::webhooks::records::identity_of(&caller)).await;
    let events = crate::EventsExtension::builder()
        .webhooks(webhooks.clone())
        .build();
    let commits = events.event::<Commit>("commit").unwrap();
    let running = fastmcp::FastMCP::new("ci")
        .extension(events.clone())
        .start()
        .await
        .unwrap();

    let busy = webhooks.senders.start("sub").unwrap();
    events.deliver_webhooks().await.unwrap();
    assert!(webhooks.load_progress("sub").await.unwrap().is_none());
    drop(busy);

    let places = [(); 4].map(|()| webhooks.senders.admit("alice").unwrap());
    events.deliver_webhooks().await.unwrap();
    assert!(webhooks.load_progress("sub").await.unwrap().is_none());

    drop(places);
    events.deliver_webhooks().await.unwrap();
    let progress = webhooks.load_progress("sub").await.unwrap().unwrap();
    assert_eq!(progress.cursor, Some(commits.head().await.unwrap()));

    // The subscription can expire independently of its index and cursor.
    let key = crate::webhooks::records::subscription_key("sub");
    webhooks.remove(&key).await.unwrap();
    events.deliver_webhooks().await.unwrap();
    assert!(webhooks.load_progress("sub").await.unwrap().is_none());
    running.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_corrupt_subscription_cannot_run_a_reader_anonymously() {
    let webhooks = Webhooks::new().without_sender();
    indexed_subscription(&webhooks, fastmcp::protocol::JsonObject::new()).await;
    let events = crate::EventsExtension::builder().webhooks(webhooks).build();
    let (reads, observed) = tokio::sync::mpsc::unbounded_channel();
    events
        .event::<Commit>("commit")
        .unwrap()
        .reader(move |ctx, _| {
            let _ = reads.send(ctx.access_token());
            async { Ok(crate::Batch::default()) }
        })
        .unwrap();
    let running = fastmcp::FastMCP::new("ci")
        .extension(events.clone())
        .start()
        .await
        .unwrap();

    events.deliver_webhooks().await.unwrap();

    assert!(observed.is_empty());
    running.stop().await;
}

#[tokio::test(start_paused = true)]
async fn the_sender_resumes_after_an_unreadable_index_is_repaired() {
    let webhooks = Webhooks::new();
    let caller = fastmcp::AccessToken::new("token", "alice", []);
    indexed_subscription(&webhooks, crate::webhooks::records::identity_of(&caller)).await;
    let key = crate::webhooks::records::event_index("commit");
    let index = webhooks.index(&key).await.unwrap();
    let ttl = Duration::from_secs(60);
    webhooks
        .put(&key, &serde_json::json!({"sub":"broken"}), ttl)
        .await
        .unwrap();

    let events = crate::EventsExtension::builder()
        .webhooks(webhooks.clone())
        .build();
    let commits = events.event::<Commit>("commit").unwrap();
    let running = fastmcp::FastMCP::new("ci")
        .extension(events)
        .start()
        .await
        .unwrap();
    tokio::time::sleep(Duration::from_secs(1)).await;
    assert!(webhooks.load_progress("sub").await.unwrap().is_none());

    webhooks.put(&key, &index, ttl).await.unwrap();
    tokio::time::sleep(Duration::from_secs(5)).await;
    let progress = webhooks.load_progress("sub").await.unwrap().unwrap();
    assert_eq!(progress.cursor, Some(commits.head().await.unwrap()));
    running.stop().await;
}
