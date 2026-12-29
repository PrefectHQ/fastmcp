//! What the sender delivers to each subscription and when.

use std::{
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use fastmcp::FastMCP;
use fastmcp_events::{
    Batch, Event, EventError, EventsExtension, TIMESTAMP_TOLERANCE, Webhooks, verify_webhook,
};
use serde_json::{Map, Value, json};

use crate::{
    receiver::{Reply, echo},
    support::{Commit, Fixture, Options, fixture, fixture_with, token},
};

fn unsubscribe_params(fixture: &Fixture) -> Value {
    json!({ "name": "commit", "arguments": { "repo": "api" }, "delivery": { "url": fixture.receiver.url("/hook") } })
}

/// Answers verification and then `status` for everything else.
fn status(status: u16) -> impl Fn(&crate::receiver::Seen) -> Reply + Send + Sync {
    move |seen| match seen.kind().as_str() {
        "verification" => echo(seen),
        _ => Reply::Status(status, String::new()),
    }
}

#[tokio::test]
async fn emitted_events_are_posted_signed_and_in_order() {
    let mut fixture = fixture().await;
    let subscribed = fixture.subscribe().await;
    fixture.emit(1).await;
    let meta: Map<String, Value> = serde_json::from_value(json!({ "trace": "t1" })).unwrap();
    let commit = Commit {
        repo: "api".to_owned(),
        n: 2,
    };
    fixture
        .commits
        .emit_event(Event::new(commit).id("c2").meta(meta))
        .await
        .unwrap();
    fixture.deliver().await;
    let first = fixture.receiver.next().await;
    let second = fixture.receiver.next().await;
    let body = verify_webhook(
        &[&fixture.secret],
        &first.headers,
        &first.body,
        TIMESTAMP_TOLERANCE,
    )
    .unwrap();
    assert_eq!(body["eventId"], "c1");
    assert_eq!(body["name"], "commit");
    assert_eq!(body["data"], json!({ "repo": "api", "n": 1 }));
    assert!(body["cursor"].is_string());
    assert!(body["timestamp"].as_str().unwrap().ends_with('Z'));
    assert_eq!(first.header("x-mcp-subscription-id"), subscribed["id"]);
    assert_eq!(first.header("content-type"), "application/json");
    assert!(first.header("webhook-id").starts_with("msg_"));
    assert_eq!(second.json()["eventId"], "c2");
    assert_eq!(second.json()["_meta"], json!({ "trace": "t1" }));
    fixture.stop().await;
}

#[tokio::test]
async fn filters_run_as_the_subscriber_without_its_bearer_token() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    fixture.deliver().await;
    fixture.receiver.next().await;
    let seen = fixture.gate.tokens().last().cloned().unwrap().unwrap();
    assert_eq!(seen.client_id, "alice");
    assert_eq!(seen.subject.as_deref(), Some("alice-user"));
    assert_eq!(seen.scopes, ["read"]);
    assert_eq!(seen.token, "");
    fixture.stop().await;
}

#[tokio::test]
async fn a_refused_read_ends_the_subscription_with_a_terminated_envelope() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    fixture.gate.revoke();
    fixture.deliver().await;
    let terminated = fixture.receiver.next().await;
    assert!(
        terminated
            .header("webhook-id")
            .starts_with("msg_terminated_")
    );
    assert_eq!(
        terminated.json(),
        json!({ "type": "terminated", "error": { "code": -32024, "message": "access revoked" } })
    );
    let gone = fixture
        .harness
        .call(
            "events/unsubscribe",
            unsubscribe_params(&fixture),
            Some(token("alice")),
        )
        .await;
    assert_eq!(gone["error"]["code"], -32023);
    fixture.stop().await;
}

#[tokio::test]
async fn a_terminated_envelope_that_fails_still_ends_the_subscription() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    fixture.gate.revoke();
    fixture.receiver.reply(status(500));
    fixture.deliver().await;
    assert_eq!(fixture.receiver.next().await.kind(), "terminated");
    let gone = fixture
        .harness
        .call(
            "events/unsubscribe",
            unsubscribe_params(&fixture),
            Some(token("alice")),
        )
        .await;
    assert_eq!(gone["error"]["code"], -32023);
    fixture.stop().await;
}

#[tokio::test]
async fn a_failed_delivery_is_retried_after_the_backoff_with_the_same_id() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    fixture.receiver.reply(status(503));
    fixture.deliver().await;
    let failed = fixture.receiver.next().await;
    fixture.deliver().await;
    assert!(fixture.receiver.drain().is_empty());
    let refreshed = fixture
        .harness
        .call(
            "events/subscribe",
            fixture.params(&fixture.receiver.url("/hook")),
            Some(token("alice")),
        )
        .await;
    let status_now = &refreshed["result"]["deliveryStatus"];
    assert_eq!(status_now["lastError"], "http_5xx");
    assert!(status_now["failedSince"].is_string());
    fixture.clock.advance(Duration::from_secs(5));
    fixture.receiver.reply(echo);
    fixture.deliver().await;
    let retried = fixture.receiver.next().await;
    assert_eq!(retried.header("webhook-id"), failed.header("webhook-id"));
    let refreshed = fixture
        .harness
        .call(
            "events/subscribe",
            fixture.params(&fixture.receiver.url("/hook")),
            Some(token("alice")),
        )
        .await;
    let status_now = &refreshed["result"]["deliveryStatus"];
    assert!(status_now.get("lastError").is_none());
    assert!(status_now["lastDeliveryAt"].is_string());
    fixture.stop().await;
}

#[tokio::test]
async fn an_event_the_receiver_refuses_for_good_is_given_up() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    fixture.emit(2).await;
    fixture
        .receiver
        .reply(|seen| match seen.json()["eventId"].as_str() {
            Some("c1") => Reply::Status(410, String::new()),
            _ => echo(seen),
        });
    fixture.deliver().await;
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c1");
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c2");
    fixture.stop().await;
}

#[tokio::test]
async fn lost_events_are_reported_with_a_gap_before_the_rest() {
    let mut fixture = fixture_with(Options {
        buffer: 2,
        ..Options::default()
    })
    .await;
    let subscribed = fixture.subscribe().await;
    for n in 1..=4 {
        fixture.emit(n).await;
    }
    fixture.receiver.reply(|seen| match seen.kind().as_str() {
        "gap" => Reply::Status(500, String::new()),
        _ => echo(seen),
    });
    fixture.deliver().await;
    let failed = fixture.receiver.next().await;
    assert_eq!(
        failed.json(),
        json!({ "type": "gap", "cursor": subscribed["cursor"] })
    );
    assert!(fixture.receiver.drain().is_empty());
    fixture.receiver.reply(echo);
    fixture.clock.advance(Duration::from_secs(5));
    fixture.deliver().await;
    let gap = fixture.receiver.next().await;
    assert_eq!(gap.header("webhook-id"), failed.header("webhook-id"));
    assert!(gap.header("webhook-id").starts_with("msg_gap_"));
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c3");
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c4");
    let refreshed = fixture
        .harness
        .call(
            "events/subscribe",
            fixture.params(&fixture.receiver.url("/hook")),
            Some(token("alice")),
        )
        .await;
    assert_eq!(refreshed["result"]["truncated"], true);
    fixture.stop().await;
}

#[tokio::test]
async fn a_subscribe_from_a_lost_cursor_reports_it_truncated() {
    let mut fixture = fixture_with(Options {
        buffer: 1,
        ..Options::default()
    })
    .await;
    let start = fixture.commits.head().await.unwrap();
    fixture.emit(1).await;
    fixture.emit(2).await;
    let mut params = fixture.params(&fixture.receiver.url("/hook"));
    params["cursor"] = json!(start);
    let answer = fixture
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(answer["result"]["truncated"], true);
    fixture.receiver.next().await;
    fixture.stop().await;
}

/// Go turned a large maxAgeMs into a negative duration and dropped every
/// event.
#[tokio::test]
async fn a_huge_max_age_replays_the_events_after_the_cursor() {
    let mut fixture = fixture().await;
    let start = fixture.commits.head().await.unwrap();
    fixture.emit(1).await;
    let mut params = fixture.params(&fixture.receiver.url("/hook"));
    params["cursor"] = json!(start);
    params["maxAgeMs"] = json!(i64::MAX);
    let answer = fixture
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(answer["result"]["cursor"], json!(start));
    fixture.receiver.next().await;
    fixture.deliver().await;
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c1");
    fixture.stop().await;
}

#[tokio::test]
async fn nothing_is_sent_after_the_lease_ends() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.clock.advance(Duration::from_secs(3601));
    fixture.emit(1).await;
    fixture.deliver().await;
    assert!(fixture.receiver.drain().is_empty());
    fixture.stop().await;
}

#[tokio::test]
async fn an_indexed_subscription_whose_record_is_gone_is_forgotten() {
    let mut fixture = fixture().await;
    let id = fixture.subscribe().await["id"].as_str().unwrap().to_owned();
    fixture.remove(&format!("sub-{id}")).await;
    fixture.deliver().await;
    let index = fixture.stored("index-commit").await.unwrap();
    assert!(!index.contains_key(&id));
    fixture.stop().await;
}

#[tokio::test]
async fn a_subscription_another_sender_holds_is_skipped() {
    let mut fixture = fixture().await;
    let id = fixture.subscribe().await["id"].as_str().unwrap().to_owned();
    fixture
        .put(&format!("sending-{id}"), json!({ "by": "other" }))
        .await;
    fixture.emit(1).await;
    fixture.deliver().await;
    assert!(fixture.receiver.drain().is_empty());
    fixture.remove(&format!("sending-{id}")).await;
    fixture.deliver().await;
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c1");
    fixture.stop().await;
}

#[tokio::test]
async fn a_subscription_whose_progress_is_lost_starts_from_now() {
    let mut fixture = fixture().await;
    let id = fixture.subscribe().await["id"].as_str().unwrap().to_owned();
    fixture.remove(&format!("progress-{id}")).await;
    fixture.emit(1).await;
    fixture.deliver().await;
    fixture.emit(2).await;
    fixture.deliver().await;
    assert_eq!(fixture.receiver.next().await.json()["eventId"], "c2");
    assert!(fixture.receiver.drain().is_empty());
    fixture.stop().await;
}

#[tokio::test]
async fn a_failing_store_fails_the_pass() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.store.failing.store(true, Ordering::SeqCst);
    assert!(fixture.events.deliver_webhooks().await.is_err());
    fixture.store.failing.store(false, Ordering::SeqCst);
    fixture.stop().await;
}

#[tokio::test]
async fn delivering_needs_webhooks_and_a_started_server() {
    let none = EventsExtension::new();
    assert_eq!(
        none.deliver_webhooks().await.unwrap_err().to_string(),
        "webhook delivery is not configured"
    );
    let unstarted = EventsExtension::builder().webhooks(Webhooks::new()).build();
    assert_eq!(
        unstarted.deliver_webhooks().await.unwrap_err().to_string(),
        "the events extension has not started"
    );
}

#[tokio::test]
async fn the_sender_wakes_on_an_emit_and_a_slow_receiver_holds_up_only_its_own_subscription() {
    let mut fixture = fixture_with(Options {
        sender: true,
        webhooks: |webhooks| webhooks.send_interval(Duration::from_secs(3600)),
        ..Options::default()
    })
    .await;
    fixture.receiver.reply(
        |seen| match (seen.kind().as_str(), seen.head.contains("/slow ")) {
            ("event", true) => Reply::Hang,
            _ => echo(seen),
        },
    );
    let slow = fixture.params(&fixture.receiver.url("/slow"));
    fixture
        .harness
        .call("events/subscribe", slow, Some(token("bob")))
        .await;
    fixture.receiver.next().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    let mut fast = None;
    while fast.is_none() {
        let seen = fixture.receiver.next().await;
        fast = (!seen.head.contains("/slow ")).then_some(seen);
    }
    assert_eq!(fast.unwrap().json()["eventId"], "c1");
    fixture.stop().await;
}

#[tokio::test]
async fn a_readers_batch_is_cut_at_a_pass_with_a_gap() {
    let receiver = crate::receiver::Receiver::start().await;
    let mut receiver = receiver;
    let webhooks = Webhooks::new()
        .without_sender()
        .allow_private_addresses()
        .root_certificate(receiver.cert.clone());
    let events = EventsExtension::builder().webhooks(webhooks).build();
    let feed = events.event::<Commit>("feed").unwrap();
    let reads = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&reads);
    feed.reader(move |_, _| {
        let read = counted.fetch_add(1, Ordering::SeqCst);
        async move {
            let events = (0..150)
                .map(|n| {
                    Event::new(Commit {
                        repo: "api".to_owned(),
                        n,
                    })
                })
                .collect();
            let cursor = format!("r{read}");
            Ok(Batch {
                events,
                cursor: Some(cursor),
                ..Batch::default()
            })
        }
    })
    .unwrap();
    let harness =
        crate::support::Harness::new(FastMCP::new("events").extension(events.clone())).await;
    let secret = fastmcp_events::new_webhook_secret();
    let params =
        json!({ "name": "feed", "delivery": { "url": receiver.url("/hook"), "secret": secret } });
    let answer = harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(answer["result"]["cursor"], "r0");
    receiver.next().await;
    events.deliver_webhooks().await.unwrap();
    let seen = receiver.drain();
    assert_eq!(seen.len(), 101);
    assert_eq!(seen[0].json(), json!({ "type": "gap", "cursor": "r0" }));
    assert_eq!(seen[1].json()["cursor"], "r0");
    assert_eq!(seen[100].json()["cursor"], "r1");
    assert_eq!(seen[100].json()["data"]["n"], 99);
    harness.stop().await;
}

#[rstest::rstest]
#[case::from_now(json!({}))]
#[case::from_client_cursor(json!({"cursor":"start"}))]
#[tokio::test]
async fn a_reader_without_a_cursor_cannot_be_delivered_by_webhook(#[case] mut params: Value) {
    let events = EventsExtension::builder().webhooks(Webhooks::new()).build();
    let live = events.event::<Commit>("live").unwrap();
    live.reader(|_, _| async { Ok(Batch::<Commit>::default()) })
        .unwrap();
    let harness = crate::support::Harness::new(FastMCP::new("events").extension(events)).await;
    params["name"] = json!("live");
    params["delivery"] =
        json!({ "url": "https://localhost/hook", "secret": fastmcp_events::new_webhook_secret() });
    let answer = harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(answer["error"]["code"], -32026);
    assert_eq!(
        answer["error"]["message"],
        "'live' keeps no cursor, so it cannot be delivered by webhook; poll or push it instead"
    );
    harness.stop().await;
}

#[tokio::test]
async fn a_reader_that_fails_leaves_the_subscription_for_the_next_pass() {
    let mut receiver = crate::receiver::Receiver::start().await;
    let webhooks = Webhooks::new()
        .without_sender()
        .allow_private_addresses()
        .root_certificate(receiver.cert.clone());
    let events = EventsExtension::builder().webhooks(webhooks).build();
    let flaky = events.event::<Commit>("flaky").unwrap();
    let reads = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&reads);
    flaky
        .reader(move |_, _| {
            let read = counted.fetch_add(1, Ordering::SeqCst);
            async move {
                match read {
                    0 => Ok(Batch {
                        cursor: Some("r".to_owned()),
                        ..Batch::default()
                    }),
                    1 => Err("postgres://admin:hunter2@db failed".into()),
                    _ => Err(EventError::new(-32000, "busy").into()),
                }
            }
        })
        .unwrap();
    let harness =
        crate::support::Harness::new(FastMCP::new("events").extension(events.clone())).await;
    let params = json!({ "name": "flaky", "delivery": { "url": receiver.url("/hook"), "secret": fastmcp_events::new_webhook_secret() } });
    let answer = harness
        .call("events/subscribe", params.clone(), Some(token("alice")))
        .await;
    receiver.next().await;
    assert!(answer.get("error").is_none(), "{answer}");
    events.deliver_webhooks().await.unwrap();
    events.deliver_webhooks().await.unwrap();
    assert!(receiver.drain().is_empty());
    let refreshed = harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    assert_eq!(
        refreshed["error"],
        json!({ "code": -32000, "message": "busy" })
    );
    harness.stop().await;
}
