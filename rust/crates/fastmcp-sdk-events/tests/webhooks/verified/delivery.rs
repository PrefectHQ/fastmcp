//! Progress and cleanup when delivery cannot reach the receiver.

use std::time::Duration;

use serde_json::json;

use super::{CLIENT, ID, URL, subscribe, token, verified};

#[derive(Clone, Copy, Debug)]
enum Delivery {
    Event,
    Gap,
    Termination,
    EmptyPage,
}

fn take_over_during_delivery(
    f: &super::Fixture<()>,
    delivery: Delivery,
) -> tokio::sync::mpsc::UnboundedReceiver<()> {
    let (reads, seen) = tokio::sync::mpsc::unbounded_channel();
    let store = f.store.clone();
    f.commits
        .reader(move |_, _| {
            let _ = reads.send(());
            store.take_over_after_lease_read(ID);
            async move {
                let mut page = fastmcp_events::Batch {
                    cursor: Some("next".into()),
                    ..fastmcp_events::Batch::default()
                };
                match delivery {
                    Delivery::Event => {
                        page.events
                            .push(fastmcp_events::Event::new(crate::support::Commit {
                                repo: "api".into(),
                                n: 1,
                            }));
                    }
                    Delivery::Gap => page.truncated = true,
                    Delivery::Termination => {
                        return Err(fastmcp_events::EventError::forbidden("revoked").into());
                    }
                    Delivery::EmptyPage => page.has_more = true,
                }
                Ok(page)
            }
        })
        .unwrap();
    seen
}

#[rstest::rstest]
#[case::event(Delivery::Event)]
#[case::gap(Delivery::Gap)]
#[case::termination(Delivery::Termination)]
#[tokio::test(start_paused = true)]
async fn a_sender_that_loses_its_claim_during_a_post_leaves_the_lease_and_progress_intact(
    #[case] delivery: Delivery,
) {
    let f = verified().await;
    subscribe(&f).await;
    let key = format!("progress-{ID}");
    let before = f.stored(&key).await.unwrap();
    let reads = take_over_during_delivery(&f, delivery);
    f.deliver().await;
    assert_eq!(reads.len(), 1);
    assert_eq!(
        f.stored(&format!("sending-{ID}")).await.unwrap()["by"],
        "second"
    );
    assert_eq!(f.stored(&key).await.unwrap(), before);
    assert!(f.stored(&format!("sub-{ID}")).await.is_some());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_sender_losing_its_claim_between_pages_stops_before_the_next_read() {
    let f = verified().await;
    subscribe(&f).await;
    let reads = take_over_during_delivery(&f, Delivery::EmptyPage);
    f.deliver().await;
    assert_eq!(reads.len(), 1);
    assert_eq!(
        f.stored(&format!("sending-{ID}")).await.unwrap()["by"],
        "second"
    );
    assert_eq!(
        f.stored(&format!("progress-{ID}")).await.unwrap()["cursor"],
        "next"
    );
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_failed_first_write_releases_the_cursor_and_reservation() {
    let f = verified().await;
    f.store
        .reject_writes_to(format!("sub-{ID}"), Duration::ZERO);

    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")))
        .await;

    assert_eq!(answer["error"]["code"], -32603);
    assert!(f.stored(&format!("progress-{ID}")).await.is_none());
    assert!(f.stored(CLIENT).await.unwrap().get(ID).is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn an_orphaned_delivery_releases_progress_and_event_index() {
    let f = verified().await;
    subscribe(&f).await;
    f.remove(&format!("sub-{ID}")).await;

    f.deliver().await;

    assert!(f.stored(&format!("progress-{ID}")).await.is_none());
    assert!(f.stored("index-commit").await.unwrap().get(ID).is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn another_senders_claim_defers_even_a_revocation() {
    let f = verified().await;
    subscribe(&f).await;
    f.emit(1).await;
    f.gate.revoke();
    let claim = format!("sending-{ID}");
    f.put(&claim, json!({"by":"second"})).await;

    f.deliver().await;
    assert!(f.stored(&format!("sub-{ID}")).await.is_some());
    assert_eq!(f.stored(&claim).await.unwrap()["by"], "second");

    f.remove(&claim).await;
    f.deliver().await;
    assert!(f.stored(&format!("sub-{ID}")).await.is_none());
    assert!(f.stored(CLIENT).await.unwrap().get(ID).is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_transient_reader_error_preserves_progress_and_the_lease() {
    let f = verified().await;
    subscribe(&f).await;
    let key = format!("progress-{ID}");
    let progress = f.stored(&key).await.unwrap();
    f.commits
        .reader(|_, _| async { Err("temporarily unavailable".into()) })
        .unwrap();

    f.deliver().await;

    assert!(f.stored(&format!("sub-{ID}")).await.is_some());
    assert_eq!(f.stored(&key).await.unwrap(), progress);
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn replay_waits_at_the_requested_cursor_during_backoff() {
    let f = verified().await;
    let mut params = f.params(URL);
    let start = f.commits.head().await.unwrap();
    params["cursor"] = json!(start);
    let commit = crate::support::Commit {
        repo: "api".into(),
        n: 1,
    };
    let event = fastmcp_events::Event::new(commit)
        .meta([("branch".into(), json!("main"))].into_iter().collect());
    f.commits.emit_event(event).await.unwrap();
    let answer = f
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(answer["result"]["cursor"], start);

    f.deliver().await;
    f.deliver().await;

    let progress = f.stored(&format!("progress-{ID}")).await.unwrap();
    assert_eq!(progress["cursor"], start);
    assert_eq!(progress["attempts"], 1);
    assert_eq!(progress["last_error"], "connection_refused");
    f.stop().await;
}

#[rstest::rstest]
#[case::gap(true, "gap-before")]
#[case::first_event(false, "c1")]
#[tokio::test(start_paused = true)]
async fn retries_begin_with_the_first_unsent_item_in_a_batch(
    #[case] truncated: bool,
    #[case] failing: &str,
) {
    let f = verified().await;
    f.commits
        .reader(move |_, poll| async move {
            let events = [1, 2].map(|n| {
                fastmcp_events::Event::new(crate::support::Commit {
                    repo: "api".to_owned(),
                    n,
                })
                .id(format!("c{n}"))
            });
            let cursor = if poll.cursor.is_some() {
                "after"
            } else {
                "before"
            };
            Ok(fastmcp_events::Batch {
                cursor: Some(cursor.into()),
                events: events.into(),
                truncated,
                ..fastmcp_events::Batch::default()
            })
        })
        .unwrap();
    subscribe(&f).await;

    f.deliver().await;
    let progress = f.stored(&format!("progress-{ID}")).await.unwrap();
    assert_eq!(progress["cursor"], "before");
    assert_eq!(progress["failing"], failing);
    assert_eq!(progress["attempts"], 1);
    f.stop().await;
}

// Advance the store clock along with Tokio's paused clock so leases
// can expire while the reader is asleep.
fn slow_reader(f: &super::Fixture<()>) {
    let clock = f.clock.clone();
    f.commits
        .reader(move |_, _| {
            let clock = clock.clone();
            async move {
                for _ in 0..9 {
                    tokio::time::sleep(Duration::from_secs(5)).await;
                    clock.advance(Duration::from_secs(5));
                }
                Ok(fastmcp_events::Batch {
                    cursor: Some("after".into()),
                    ..fastmcp_events::Batch::default()
                })
            }
        })
        .unwrap();
}

#[tokio::test(start_paused = true)]
async fn a_read_longer_than_the_sending_claim_still_advances_progress() {
    let f = verified().await;
    subscribe(&f).await;
    slow_reader(&f);

    tokio::time::timeout(Duration::from_secs(50), f.deliver())
        .await
        .unwrap();
    let progress = f.stored(&format!("progress-{ID}")).await.unwrap();
    assert_eq!(progress["cursor"], "after");
    assert!(f.stored(&format!("sending-{ID}")).await.is_none());
    f.stop().await;
}
