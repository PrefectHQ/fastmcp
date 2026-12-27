//! `events/subscribe` and `events/unsubscribe`.

use std::{sync::atomic::Ordering, time::Duration};

use fastmcp_events::{TIMESTAMP_TOLERANCE, verify_webhook};
use rstest::rstest;
use serde_json::{Value, json};

use crate::{
    receiver::{Reply, echo},
    support::{Fixture, Options, fixture, fixture_with, token, without_receiver},
};

async fn subscribe_error<R>(fixture: &Fixture<R>, params: Value) -> Value {
    let answer = fixture
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    answer["error"].clone()
}

#[tokio::test]
async fn a_subscribe_verifies_the_url_and_returns_the_lease() {
    let mut fixture = fixture().await;
    let params = fixture.params(&fixture.receiver.url("/hook"));
    let answer = fixture
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    let challenge = fixture.receiver.next().await;
    let body = verify_webhook(
        &[&fixture.secret],
        &challenge.headers,
        &challenge.body,
        TIMESTAMP_TOLERANCE,
    )
    .unwrap();
    assert_eq!(body["type"], "verification");
    assert!(
        challenge
            .header("webhook-id")
            .starts_with("msg_verification_")
    );
    let result = &answer["result"];
    let id = result["id"].as_str().unwrap();
    assert_eq!(challenge.header("x-mcp-subscription-id"), id);
    assert!(id.starts_with("sub_") && id.len() == 28);
    assert_eq!(result["truncated"], false);
    assert_eq!(result["resultType"], "complete");
    assert!(result["cursor"].is_string());
    assert!(result.get("deliveryStatus").is_none());
    fixture.stop().await;
}

#[tokio::test]
async fn a_refresh_reports_delivery_status_without_a_second_challenge() {
    let mut fixture = fixture().await;
    let first = fixture.subscribe().await;
    let params = fixture.params(&fixture.receiver.url("/hook"));
    let answer = fixture
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    let result = &answer["result"];
    assert_eq!(result["id"], first["id"]);
    assert_eq!(result["deliveryStatus"], json!({ "active": true }));
    assert!(fixture.receiver.drain().is_empty());
    fixture.stop().await;
}

#[rstest]
#[case::default(None, 3600)]
#[case::short(Some(json!(1)), 60)]
#[case::zero(Some(json!(0)), 60)]
#[case::between(Some(json!(120_000)), 120)]
#[case::long(Some(json!(7_200_000)), 3600)]
#[case::past_a_duration_in_nanoseconds(Some(json!(i64::MAX)), 3600)]
#[tokio::test]
async fn the_lease_is_the_suggestion_clamped_to_the_limits(
    #[case] ttl_ms: Option<Value>,
    #[case] seconds: u64,
) {
    let fixture = fixture().await;
    let mut params = fixture.params(&fixture.receiver.url("/hook"));
    if let Some(ttl_ms) = ttl_ms {
        params["ttlMs"] = ttl_ms;
    }
    let answer = fixture
        .harness
        .call("events/subscribe", params, Some(token("alice")))
        .await;
    let now = fastmcp::store::Clock::now(&fixture.clock);
    let refresh_before = answer["result"]["refreshBefore"].as_str().unwrap();
    let expected = time::OffsetDateTime::from(now + Duration::from_secs(seconds));
    let parsed = time::OffsetDateTime::parse(
        refresh_before,
        &time::format_description::well_known::Rfc3339,
    )
    .unwrap();
    assert!(
        (parsed - expected).abs() < time::Duration::milliseconds(1),
        "{refresh_before}"
    );
    fixture.stop().await;
}

#[rstest]
#[case::http_url(json!({"url": "http://localhost/hook", "secret": "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"}), "delivery.url must be an https URL")]
#[case::not_a_url(json!({"url": "hook", "secret": "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"}), "delivery.url must be an https URL")]
#[case::bad_secret(json!({"url": "https://localhost/hook", "secret": "hunter2"}), "delivery.secret: A webhook secret starts with whsec_")]
#[tokio::test]
async fn a_bad_target_is_invalid_params(#[case] delivery: Value, #[case] message: &str) {
    let fixture = without_receiver().await;
    let params = json!({ "name": "commit", "arguments": { "repo": "api" }, "delivery": delivery });
    let error = subscribe_error(&fixture, params).await;
    assert_eq!(error["code"], -32602);
    assert_eq!(error["message"], message);
    fixture.stop().await;
}

#[rstest]
#[case::ttl("ttlMs")]
#[case::max_age("maxAgeMs")]
#[tokio::test]
async fn a_negative_count_of_milliseconds_is_invalid_params(#[case] field: &str) {
    let fixture = without_receiver().await;
    let mut params = fixture.params("https://example.org/hook");
    params[field] = json!(-1);
    let error = subscribe_error(&fixture, params).await;
    assert_eq!(error["code"], -32602);
    fixture.stop().await;
}

#[tokio::test]
async fn a_mode_other_than_webhook_is_invalid_params() {
    let fixture = without_receiver().await;
    let mut params = fixture.params("https://example.org/hook");
    params["delivery"]["mode"] = json!("push");
    let error = subscribe_error(&fixture, params).await;
    assert_eq!(error["code"], -32602);
    fixture.stop().await;
}

#[rstest]
#[case::subscribe("events/subscribe")]
#[case::unsubscribe("events/unsubscribe")]
#[tokio::test]
async fn an_anonymous_client_is_forbidden(#[case] method: &str) {
    let fixture = without_receiver().await;
    let params = fixture.params("https://example.org/hook");
    let answer = fixture.harness.call(method, params, None).await;
    assert_eq!(answer["error"]["code"], -32024);
    assert_eq!(
        answer["error"]["message"],
        "Webhook delivery requires an authenticated client"
    );
    fixture.stop().await;
}

#[tokio::test]
async fn an_unknown_event_is_not_found() {
    let fixture = without_receiver().await;
    let mut params = fixture.params("https://example.org/hook");
    params["name"] = json!("deploy");
    let error = subscribe_error(&fixture, params).await;
    assert_eq!(error["code"], -32023);
    assert_eq!(error["data"], json!({ "kind": "event" }));
    fixture.stop().await;
}

#[tokio::test]
async fn bad_arguments_are_invalid_params() {
    let fixture = without_receiver().await;
    let mut params = fixture.params("https://example.org/hook");
    params["arguments"] = json!({ "repo": 7 });
    let error = subscribe_error(&fixture, params).await;
    assert_eq!(error["code"], -32602);
    fixture.stop().await;
}

#[rstest]
#[case::not_echoed(Reply::Status(200, "{}".to_owned()), "challenge_failed")]
#[case::not_json(Reply::Status(200, "ok".to_owned()), "challenge_failed")]
#[case::server_error(Reply::Status(500, String::new()), "http_5xx")]
#[case::redirect(Reply::Status(302, String::new()), "http_5xx")]
#[case::client_error(Reply::Status(404, String::new()), "http_4xx")]
#[case::gone(Reply::Status(410, String::new()), "http_4xx")]
#[case::not_http(Reply::Raw(b"nonsense\r\n\r\n".to_vec()), "connection_refused")]
#[case::too_long(Reply::Raw(format!("HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n{{\"challenge\": \"{}\"}}", "x".repeat(70_000)).into_bytes()), "challenge_failed")]
#[tokio::test]
async fn a_url_that_does_not_echo_the_challenge_is_refused(
    #[case] reply: Reply,
    #[case] reason: &str,
) {
    let fixture = fixture().await;
    let reply = std::sync::Mutex::new(Some(reply));
    fixture
        .receiver
        .reply(move |_| reply.lock().unwrap().take().unwrap_or(Reply::Hang));
    let error = subscribe_error(&fixture, fixture.params(&fixture.receiver.url("/hook"))).await;
    assert_eq!(error["code"], -32027);
    assert_eq!(error["data"], json!({ "reason": reason }));
    fixture.stop().await;
}

#[tokio::test]
async fn an_untrusted_certificate_is_a_tls_error() {
    let fixture = fixture().await;
    let other = crate::receiver::Receiver::start().await;
    let error = subscribe_error(&fixture, fixture.params(&other.url("/hook"))).await;
    assert_eq!(error["data"], json!({ "reason": "tls_error" }));
    fixture.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_url_that_never_answers_times_out() {
    let fixture = fixture().await;
    fixture.receiver.reply(|_| Reply::Hang);
    let error = subscribe_error(&fixture, fixture.params(&fixture.receiver.url("/hook"))).await;
    assert_eq!(error["data"], json!({ "reason": "timeout" }));
    fixture.stop().await;
}

#[rstest]
#[case::loopback_name("https://localhost:1/hook")]
#[case::loopback_address("https://127.0.0.1:1/hook")]
#[case::loopback_v6("https://[::1]:1/hook")]
#[case::unresolvable("https://nowhere.invalid/hook")]
#[tokio::test]
async fn a_url_that_reaches_no_public_address_is_refused(#[case] url: &str) {
    let fixture = without_receiver().await;
    let error = subscribe_error(&fixture, fixture.params(url)).await;
    assert_eq!(error["code"], -32027);
    assert_eq!(error["data"], json!({ "reason": "connection_refused" }));
    fixture.stop().await;
}

#[tokio::test]
async fn credentials_in_the_url_are_not_sent() {
    let mut fixture = fixture().await;
    let url = format!(
        "https://user:pass@127.0.0.1:{}/hook",
        fixture.receiver.addr.port()
    );
    let answer = fixture
        .harness
        .call(
            "events/subscribe",
            fixture.params(&url),
            Some(token("alice")),
        )
        .await;
    assert!(answer.get("error").is_none(), "{answer}");
    let challenge = fixture.receiver.next().await;
    assert!(!challenge.headers.contains_key("authorization"));
    assert!(challenge.head.starts_with("POST /hook "));
    fixture.stop().await;
}

#[tokio::test]
async fn a_client_at_its_limit_is_refused_and_a_failed_subscribe_frees_its_place() {
    let mut fixture = fixture_with(Options {
        webhooks: |webhooks| webhooks.max_subscriptions_per_client(1),
        ..Options::default()
    })
    .await;
    fixture
        .receiver
        .reply(|_| Reply::Status(500, String::new()));
    let failed = subscribe_error(&fixture, fixture.params(&fixture.receiver.url("/a"))).await;
    assert_eq!(failed["code"], -32027);
    fixture.receiver.reply(echo);
    fixture.subscribe().await;
    let error = subscribe_error(&fixture, fixture.params(&fixture.receiver.url("/b"))).await;
    assert_eq!(error["code"], -32025);
    assert_eq!(
        error["message"],
        "Too many webhook subscriptions for this client"
    );
    assert_eq!(error["data"], json!({ "limit": "subscriptions", "max": 1 }));
    fixture.stop().await;
}

#[tokio::test]
async fn a_host_has_a_limited_number_of_challenges_a_minute() {
    let mut fixture = fixture_with(Options {
        webhooks: |webhooks| webhooks.max_verifications_per_host(1),
        ..Options::default()
    })
    .await;
    fixture.subscribe().await;
    let error = subscribe_error(&fixture, fixture.params(&fixture.receiver.url("/other"))).await;
    assert_eq!(error["code"], -32025);
    assert_eq!(error["data"], json!({ "limit": "verifications", "max": 1 }));
    fixture.clock.advance(Duration::from_secs(61));
    let answer = fixture
        .harness
        .call(
            "events/subscribe",
            fixture.params(&fixture.receiver.url("/other")),
            Some(token("alice")),
        )
        .await;
    assert!(answer.get("error").is_none(), "{answer}");
    fixture.stop().await;
}

#[tokio::test]
async fn no_limits_when_set_to_zero() {
    let mut fixture = fixture_with(Options {
        webhooks: |webhooks| {
            webhooks
                .max_subscriptions_per_client(0)
                .max_verifications_per_host(0)
        },
        ..Options::default()
    })
    .await;
    fixture.subscribe().await;
    let answer = fixture
        .harness
        .call(
            "events/subscribe",
            fixture.params(&fixture.receiver.url("/b")),
            Some(token("alice")),
        )
        .await;
    assert!(answer.get("error").is_none(), "{answer}");
    fixture.stop().await;
}

#[tokio::test]
async fn a_store_failure_is_masked() {
    let fixture = without_receiver().await;
    fixture.store.failing.store(true, Ordering::SeqCst);
    let error = subscribe_error(&fixture, fixture.params("https://example.org/hook")).await;
    assert_eq!(
        error,
        json!({ "code": -32603, "message": "Internal server error" })
    );
    let params = json!({ "name": "commit", "arguments": { "repo": "api" }, "delivery": { "url": "https://example.org/hook" } });
    let answer = fixture
        .harness
        .call("events/unsubscribe", params, Some(token("alice")))
        .await;
    assert_eq!(
        answer["error"],
        json!({ "code": -32603, "message": "Internal server error" })
    );
    fixture.stop().await;
}

#[tokio::test]
async fn unsubscribe_removes_the_subscription_once() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    let params = json!({ "name": "commit", "arguments": { "repo": "api" }, "delivery": { "url": fixture.receiver.url("/hook") } });
    let removed = fixture
        .harness
        .call("events/unsubscribe", params.clone(), Some(token("alice")))
        .await;
    assert_eq!(removed["result"]["resultType"], "complete");
    let again = fixture
        .harness
        .call("events/unsubscribe", params, Some(token("alice")))
        .await;
    assert_eq!(again["error"]["code"], -32023);
    assert_eq!(again["error"]["message"], "No such subscription");
    assert_eq!(again["error"]["data"], json!({ "kind": "subscription" }));
    fixture.emit(1).await;
    fixture.deliver().await;
    assert!(fixture.receiver.drain().is_empty());
    fixture.stop().await;
}

#[tokio::test]
async fn a_refresh_the_filter_refuses_ends_the_subscription() {
    let mut fixture = fixture().await;
    fixture.subscribe().await;
    fixture.emit(1).await;
    fixture.gate.revoke();
    let error = subscribe_error(&fixture, fixture.params(&fixture.receiver.url("/hook"))).await;
    assert_eq!(error["code"], -32024);
    let params = json!({ "name": "commit", "arguments": { "repo": "api" }, "delivery": { "url": fixture.receiver.url("/hook") } });
    let gone = fixture
        .harness
        .call("events/unsubscribe", params, Some(token("alice")))
        .await;
    assert_eq!(gone["error"]["code"], -32023);
    fixture.stop().await;
}
