//! A receiver verified by a replica that permits private addresses.
//! This server must still check the destination before every delivery.

mod delivery;
mod renewal;

use std::time::Duration;

use serde_json::{Value, json};

use crate::support::{Fixture, token, without_receiver};

const URL: &str = "https://127.0.0.1/hook";
// Python's _digest(principal, url) and _digest(principal, url, name, arguments).
const CLIENT: &str = "client-af3b6f2e923b79b915e134f77ba20dcd";
const VERIFIED: &str = "verified-1fed9da94ac63947c0bf21c8b75744a2";
const ID: &str = "sub_637800f5a4c34d7b5b0f6d59";

async fn verified() -> Fixture<()> {
    let fixture = without_receiver().await;
    fixture.put(VERIFIED, json!({"verified": true})).await;
    fixture
}

async fn subscribe(f: &Fixture<()>) -> Value {
    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")))
        .await;
    assert!(answer.get("error").is_none(), "{answer}");
    answer["result"].clone()
}

#[tokio::test(start_paused = true)]
async fn an_existing_verification_does_not_bypass_address_checks() {
    let f = verified().await;
    let original = subscribe(&f).await;
    f.emit(1).await;
    f.deliver().await;
    let refreshed = subscribe(&f).await;

    assert_eq!(refreshed["id"], ID);
    assert_eq!(refreshed["cursor"], original["cursor"]);
    assert_eq!(
        refreshed["deliveryStatus"]["lastError"],
        "connection_refused"
    );
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn verification_is_scoped_to_the_subscribing_principal() {
    let f = verified().await;
    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("bob")))
        .await;
    assert_eq!(answer["error"]["code"], -32027);
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn retries_stop_after_ten_minutes_even_when_the_receiver_never_answers() {
    let f = verified().await;
    subscribe(&f).await;
    f.emit(1).await;
    f.deliver().await;
    f.clock.advance(Duration::from_secs(601));
    f.deliver().await;
    let refreshed = subscribe(&f).await;

    assert_eq!(refreshed["cursor"], f.commits.head().await.unwrap());
    assert!(refreshed["deliveryStatus"].get("failedSince").is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn another_principal_cannot_remove_a_subscription() {
    let f = verified().await;
    subscribe(&f).await;
    let params = f.params(URL);
    let refused = f
        .harness
        .call("events/unsubscribe", params.clone(), Some(token("bob")))
        .await;
    let removed = f
        .harness
        .call("events/unsubscribe", params, Some(token("alice")))
        .await;
    assert_eq!(refused["error"]["code"], -32023);
    assert_eq!(removed["result"]["resultType"], "complete");
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn empty_pages_cannot_keep_a_delivery_running_indefinitely() {
    let f = verified().await;
    f.commits
        .reader(|_, poll| async move {
            let page = poll.cursor.as_deref().unwrap_or("0").parse::<usize>()?;
            let cursor = Some((page + 1).to_string());
            Ok(fastmcp_events::Batch {
                cursor,
                has_more: page <= 100,
                ..fastmcp_events::Batch::default()
            })
        })
        .unwrap();
    subscribe(&f).await;
    f.deliver().await;
    let refreshed = subscribe(&f).await;

    assert_eq!(refreshed["cursor"], "101");
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn an_age_limit_that_drops_the_whole_backlog_starts_at_the_head() {
    let f = verified().await;
    let mut params = f.params(URL);
    params["cursor"] = json!(f.commits.head().await.unwrap());
    params["maxAgeMs"] = json!(0);
    let commit = crate::support::Commit {
        repo: "api".to_owned(),
        n: 1,
    };
    let old = fastmcp_events::Event::new(commit).timestamp(std::time::UNIX_EPOCH);
    f.commits.emit_event(old).await.unwrap();

    let answer = f
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(answer["result"]["truncated"], true);
    assert_eq!(answer["result"]["cursor"], f.commits.head().await.unwrap());
    f.stop().await;
}

#[rstest::rstest]
#[case::event(false)]
#[case::gap(true)]
#[tokio::test(start_paused = true)]
async fn a_lease_that_expires_during_a_read_leaves_no_new_progress(#[case] truncated: bool) {
    let f = verified().await;
    subscribe(&f).await;
    let clock = f.clock.clone();
    f.commits
        .reader(move |_, _| {
            clock.advance(Duration::from_secs(3601));
            async move {
                let commit = crate::support::Commit {
                    repo: "api".to_owned(),
                    n: 1,
                };
                Ok(fastmcp_events::Batch {
                    events: vec![fastmcp_events::Event::new(commit)],
                    cursor: Some("after".into()),
                    truncated,
                    ..fastmcp_events::Batch::default()
                })
            }
        })
        .unwrap();

    f.deliver().await;
    assert!(f.stored(&format!("progress-{ID}")).await.is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn an_empty_gap_is_reported_once_on_refresh() {
    let f = verified().await;
    subscribe(&f).await;
    f.commits
        .reader(|_, _| async {
            Ok(fastmcp_events::Batch {
                cursor: Some("after".into()),
                truncated: true,
                ..fastmcp_events::Batch::default()
            })
        })
        .unwrap();

    f.deliver().await;
    let first = subscribe(&f).await;
    let second = subscribe(&f).await;
    assert_eq!(first["truncated"], true);
    assert_eq!(second["truncated"], false);
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn an_unindexed_subscription_fails_without_leaving_a_reservation() {
    let f = verified().await;
    f.store
        .lose_event_index
        .store(true, std::sync::atomic::Ordering::SeqCst);
    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")))
        .await;

    assert_eq!(
        answer["error"],
        json!({"code":-32603,"message":"Internal server error"})
    );
    assert!(f.stored(&format!("sub-{ID}")).await.is_none());
    assert!(f.stored(&format!("progress-{ID}")).await.is_none());
    let client = f.stored(CLIENT).await;
    assert!(client.is_none_or(|index| index.is_empty()));
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_lost_index_refresh_does_not_extend_or_remove_the_previous_lease() {
    let f = verified().await;
    subscribe(&f).await;
    let key = format!("sub-{ID}");
    let lease = f.stored(&key).await.unwrap();
    let places = f.stored(CLIENT).await.unwrap();
    f.clock.advance(Duration::from_secs(60));
    f.store
        .lose_event_index
        .store(true, std::sync::atomic::Ordering::SeqCst);

    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")))
        .await;

    assert_eq!(answer["error"]["code"], -32603);
    assert_eq!(f.stored(&key).await.unwrap(), lease);
    assert_eq!(f.stored(CLIENT).await.unwrap(), places);
    f.stop().await;
}
