use std::time::Duration;

use rstest::rstest;

use super::Webhooks;

#[rstest]
#[case::object(serde_json::json!({"cursor": "position", "lastError": null}), serde_json::json!({"cursor": "position"}))]
#[case::array(serde_json::json!([null, "position"]), serde_json::json!([null, "position"]))]
fn only_object_members_with_null_values_are_omitted(
    #[case] input: serde_json::Value,
    #[case] expected: serde_json::Value,
) {
    assert_eq!(super::without_nulls(input), expected);
}

#[rstest]
#[case::short(Some(0), 30)]
#[case::ordinary(Some(90_000), 90)]
#[case::long(Some(u64::MAX), 120)]
#[case::absent(None, 120)]
fn leases_stay_within_the_configured_range(#[case] requested: Option<u64>, #[case] seconds: u64) {
    let webhooks = Webhooks::default().leases(Duration::from_secs(30), Duration::from_secs(120));
    assert_eq!(webhooks.grant(requested), Duration::from_secs(seconds));
}

#[test]
#[should_panic(expected = "the shortest webhook lease must be positive")]
fn leases_cannot_be_empty() {
    let _ = Webhooks::new().leases(Duration::ZERO, Duration::from_secs(120));
}

#[test]
#[should_panic(expected = "the webhook send interval must be positive")]
fn a_sender_cannot_spin_without_a_delay() {
    let _ = Webhooks::new().send_interval(Duration::ZERO);
}

#[tokio::test]
async fn challenges_are_limited_per_host_until_the_window_lapses() {
    use fastmcp::store::ManualClock;
    let clock = ManualClock::new(std::time::UNIX_EPOCH);
    let webhooks = Webhooks::new()
        .clock(clock.clone())
        .max_verifications_per_host(1);
    webhooks.count_verification("one.example").await.unwrap();
    webhooks.count_verification("two.example").await.unwrap();
    let refused = webhooks
        .count_verification("one.example")
        .await
        .unwrap_err();
    assert_eq!(
        refused.downcast_ref::<crate::EventError>().unwrap().code(),
        crate::RESOURCE_EXHAUSTED
    );

    clock.advance(Duration::from_secs(61));
    webhooks.count_verification("one.example").await.unwrap();
}

#[tokio::test(start_paused = true)]
async fn a_refused_reservation_does_not_take_a_second_place() {
    let webhooks = Webhooks::new().max_subscriptions_per_client(1);
    webhooks.reserve("client", "first").await.unwrap();
    let refused = webhooks.reserve("client", "second").await.unwrap_err();
    assert_eq!(
        refused.downcast_ref::<crate::EventError>().unwrap().code(),
        crate::RESOURCE_EXHAUSTED
    );
    let entries = webhooks.index("client").await.unwrap();
    assert_eq!(entries.len(), 1);
    assert!(entries.contains_key("first"));
}

#[tokio::test]
async fn disabling_the_challenge_limit_leaves_the_hosts_window_unused() {
    let hooks = Webhooks::new().max_verifications_per_host(0);
    hooks.count_verification("one.example").await.unwrap();
    hooks
        .max_verifications_per_host(1)
        .count_verification("one.example")
        .await
        .unwrap();
}
