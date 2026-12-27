//! Refresh a subscription while a read is in flight.

use std::time::Duration;

use super::{CLIENT, Fixture, ID, URL, subscribe, token, verified};

#[derive(Clone, Copy, Debug)]
enum OldRead {
    Event,
    Gap,
    Refused,
}

async fn renew_during_read(f: &Fixture<()>, outcome: OldRead) {
    use std::sync::Arc;
    use tokio::sync::Notify;

    let started = Arc::new(Notify::new());
    let renewed = Arc::new(Notify::new());
    let signals = (started.clone(), renewed.clone());
    f.commits
        .reader(move |ctx, _| {
            let (started, renewed) = signals.clone();
            async move {
                let token = ctx.access_token().unwrap();
                if ctx.method() != "events/deliver" || token.scopes.is_empty() {
                    return Ok(fastmcp_events::Batch {
                        cursor: Some("new".into()),
                        ..fastmcp_events::Batch::default()
                    });
                }
                started.notify_one();
                renewed.notified().await;
                let mut page = fastmcp_events::Batch {
                    cursor: Some("old".into()),
                    ..fastmcp_events::Batch::default()
                };
                match outcome {
                    OldRead::Event => {
                        page.events
                            .push(fastmcp_events::Event::new(crate::support::Commit {
                                repo: "api".into(),
                                n: 1,
                            }));
                    }
                    OldRead::Gap => page.truncated = true,
                    OldRead::Refused => {
                        return Err(fastmcp_events::EventError::forbidden("revoked").into());
                    }
                }
                Ok(page)
            }
        })
        .unwrap();

    let renew = async {
        started.notified().await;
        let mut caller = token("alice");
        caller.scopes.clear();
        let answer = f
            .harness
            .call("events/subscribe", f.params(URL), Some(caller))
            .await;
        assert_eq!(answer["result"]["id"], ID);
        renewed.notify_one();
    };
    tokio::time::timeout(Duration::from_secs(2), async {
        tokio::join!(renew, f.deliver())
    })
    .await
    .unwrap();
}

#[rstest::rstest]
#[case::event(OldRead::Event)]
#[case::gap(OldRead::Gap)]
#[case::terminated(OldRead::Refused)]
#[tokio::test(start_paused = true)]
async fn a_refresh_discards_the_read_under_the_previous_identity(#[case] outcome: OldRead) {
    let f = verified().await;
    let before = subscribe(&f).await;
    renew_during_read(&f, outcome).await;

    let progress = f.stored(&format!("progress-{ID}")).await.unwrap();
    assert_eq!(progress["cursor"], before["cursor"]);
    assert!(progress["last_error"].is_null());
    assert_eq!(progress["attempts"], 0);

    f.deliver().await;
    let after = f.stored(&format!("progress-{ID}")).await.unwrap();
    assert_eq!(after["cursor"], "new");
    f.stop().await;
}

#[rstest::rstest]
#[case::shorter_client_failure(CLIENT.to_owned(), 60_000)]
#[case::longer_client_failure(CLIENT.to_owned(), 3_600_000)]
#[case::shorter_subscription_failure(format!("sub-{ID}"), 60_000)]
#[case::longer_subscription_failure(format!("sub-{ID}"), 3_600_000)]
#[tokio::test(start_paused = true)]
async fn a_failed_refresh_preserves_both_indexes_and_the_lease(
    #[case] rejected: String,
    #[case] ttl: u64,
) {
    let f = verified().await;
    subscribe(&f).await;
    let key = format!("sub-{ID}");
    let lease = f.stored(&key).await.unwrap();
    let events = f.stored("index-commit").await.unwrap();
    let places = f.stored(CLIENT).await.unwrap();
    f.clock.advance(Duration::from_secs(60));
    f.store.reject_writes_to(rejected, Duration::ZERO);
    let mut params = f.params(URL);
    params["ttlMs"] = serde_json::json!(ttl);

    let answer = f
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;

    assert_eq!(answer["error"]["code"], -32603);
    assert_eq!(f.stored(&key).await.unwrap(), lease);
    assert_eq!(f.stored("index-commit").await.unwrap(), events);
    assert_eq!(f.stored(CLIENT).await.unwrap(), places);
    f.stop().await;
}

fn pause_old_reader(
    f: &Fixture<()>,
    deny: bool,
) -> (
    std::sync::Arc<tokio::sync::Notify>,
    std::sync::Arc<tokio::sync::Notify>,
) {
    use std::sync::Arc;
    use tokio::sync::Notify;
    let started = Arc::new(Notify::new());
    let resumed = Arc::new(Notify::new());
    let signals = (started.clone(), resumed.clone());
    f.commits
        .reader(move |ctx, _| {
            let (started, resumed) = signals.clone();
            async move {
                if !ctx.access_token().unwrap().scopes.is_empty() {
                    started.notify_one();
                    resumed.notified().await;
                    if deny {
                        return Err(fastmcp_events::EventError::forbidden("denied").into());
                    }
                }
                Ok(fastmcp_events::Batch {
                    cursor: Some("fresh".into()),
                    ..fastmcp_events::Batch::default()
                })
            }
        })
        .unwrap();
    (started, resumed)
}

#[tokio::test(start_paused = true)]
async fn a_failed_first_write_leaves_a_concurrent_subscription_intact() {
    let f = verified().await;
    let (started, resumed) = pause_old_reader(&f, false);
    let key = format!("sub-{ID}");
    let old = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")));
    let concurrent = async {
        started.notified().await;
        let mut caller = token("alice");
        caller.scopes.clear();
        let answer = f
            .harness
            .call("events/subscribe", f.params(URL), Some(caller))
            .await;
        assert_eq!(answer["result"]["id"], ID);
        f.store.reject_writes_to(key.clone(), Duration::ZERO);
        resumed.notify_one();
    };
    let (late, ()) = tokio::time::timeout(Duration::from_secs(2), async {
        tokio::join!(old, concurrent)
    })
    .await
    .unwrap();

    assert_eq!(late["error"]["code"], -32603);
    let lease = f.stored(&key).await.unwrap();
    assert_eq!(lease["identity"]["scopes"], serde_json::json!([]));
    assert!(f.stored(&format!("progress-{ID}")).await.is_some());
    f.stop().await;
}

#[rstest::rstest]
#[case::denied(true, -32024)]
#[case::accepted(false, -32603)]
#[tokio::test(start_paused = true)]
async fn a_late_refresh_cannot_replace_or_delete_a_newer_lease(
    #[case] deny: bool,
    #[case] error: i32,
) {
    let f = verified().await;
    subscribe(&f).await;
    let (started, resumed) = pause_old_reader(&f, deny);
    let old = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")));
    let renew = async {
        started.notified().await;
        let mut caller = token("alice");
        caller.scopes.clear();
        let answer = f
            .harness
            .call("events/subscribe", f.params(URL), Some(caller))
            .await;
        assert_eq!(answer["result"]["id"], ID);
        resumed.notify_one();
    };
    let (late, ()) =
        tokio::time::timeout(Duration::from_secs(2), async { tokio::join!(old, renew) })
            .await
            .unwrap();

    assert_eq!(late["error"]["code"], error);
    let lease = f.stored(&format!("sub-{ID}")).await.unwrap();
    assert_eq!(lease["identity"]["scopes"], serde_json::json!([]));
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_late_read_cannot_take_another_senders_claim() {
    let f = verified().await;
    subscribe(&f).await;
    let (started, resumed) = pause_old_reader(&f, true);
    let key = format!("sending-{ID}");
    let takeover = async {
        started.notified().await;
        f.clock.advance(Duration::from_secs(30));
        f.put(&key, serde_json::json!({"by":"second"})).await;
        resumed.notify_one();
    };
    tokio::time::timeout(Duration::from_secs(2), async {
        tokio::join!(f.deliver(), takeover)
    })
    .await
    .unwrap();

    assert_eq!(f.stored(&key).await.unwrap()["by"], "second");
    assert!(f.stored(&format!("sub-{ID}")).await.is_some());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_failed_refresh_cannot_reserve_a_place_after_the_lease_expires() {
    let f = verified().await;
    let mut short = f.params(URL);
    short["ttlMs"] = serde_json::json!(60_000);
    let started = f
        .harness
        .call("events/subscribe", short, Some(token("alice")))
        .await;
    assert_eq!(started["result"]["id"], ID);
    let key = format!("sub-{ID}");
    f.store
        .reject_writes_to(key.clone(), Duration::from_secs(61));

    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")))
        .await;

    assert_eq!(answer["error"]["code"], -32603);
    assert!(f.stored(&key).await.is_none());
    assert!(f.stored(CLIENT).await.unwrap().get(ID).is_none());
    assert!(f.stored("index-commit").await.unwrap().get(ID).is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn losing_replay_support_ends_the_lease_on_refresh() {
    let f = verified().await;
    subscribe(&f).await;
    f.commits
        .reader(|_, _| async { Ok(fastmcp_events::Batch::default()) })
        .unwrap();

    let answer = f
        .harness
        .call("events/subscribe", f.params(URL), Some(token("alice")))
        .await;
    assert_eq!(answer["error"]["code"], -32026);
    assert!(f.stored(&format!("sub-{ID}")).await.is_none());
    assert!(f.stored(CLIENT).await.unwrap().get(ID).is_none());
    f.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_takeover_releases_the_old_slot_even_when_the_reader_never_returns() {
    let f = verified().await;
    subscribe(&f).await;
    let (started, _resumed) = pause_old_reader(&f, true);
    let key = format!("sending-{ID}");
    let takeover = async {
        started.notified().await;
        f.clock.advance(Duration::from_secs(30));
        f.put(&key, serde_json::json!({"by":"second"})).await;
    };
    tokio::time::timeout(Duration::from_secs(20), async {
        tokio::join!(f.deliver(), takeover)
    })
    .await
    .unwrap();

    assert_eq!(f.stored(&key).await.unwrap()["by"], "second");
    assert!(f.stored(&format!("sub-{ID}")).await.is_some());
    f.stop().await;
}
