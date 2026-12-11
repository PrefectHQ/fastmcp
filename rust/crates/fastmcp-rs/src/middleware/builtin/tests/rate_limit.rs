use std::time::Duration;

use governor::{
    Quota, RateLimiter, clock::FakeRelativeClock, state::keyed::DefaultKeyedStateStore,
};
use rstest::rstest;
use std::num::NonZeroU32;
use std::sync::atomic::AtomicU64;

use super::super::rate_limit::{
    Gate, SlidingWindowRateLimitingMiddleware as Sliding, TokenBuckets, default_burst, window_text,
};
use crate::{
    FastMCP,
    client::Client,
    middleware::{Message, RateLimitingMiddleware, SlidingWindowRateLimitingMiddleware},
};

/// A token bucket of one token a second and a burst of `burst`, on a clock
/// the test moves.
fn bucket(burst: u32) -> (RateLimitingMiddleware, FakeRelativeClock) {
    let clock = FakeRelativeClock::default();
    let limiter = RateLimitingMiddleware::with_clock(1.0, clock.clone()).burst(burst);
    (limiter, clock)
}

async fn list(client: &Client) -> String {
    match client.list_tools().await {
        Ok(_) => "ok".to_owned(),
        Err(error) => error.to_string(),
    }
}

#[tokio::test]
async fn requests_over_the_burst_are_refused_until_the_bucket_refills() {
    let (limiter, clock) = bucket(3);
    let client = Client::connect(&FastMCP::new("s").middleware(limiter))
        .await
        .unwrap();
    // `connect` made the first request, `server/discover`.

    let first = (list(&client).await, list(&client).await);
    let refused = list(&client).await;
    clock.advance(Duration::from_secs(1));
    let refilled = list(&client).await;
    client.close().await.unwrap();

    assert_eq!(
        (
            first,
            refused.contains("Rate limit exceeded for client: global (-32000)"),
            refilled
        ),
        (("ok".to_owned(), "ok".to_owned()), true, "ok".to_owned())
    );
}

#[tokio::test]
async fn each_client_id_has_its_own_bucket() {
    let (limiter, _) = bucket(1);
    let limiter = limiter.client_id(|message: &Message| message.method().to_owned());
    let client = Client::connect(&FastMCP::new("s").middleware(limiter))
        .await
        .unwrap();

    let outcomes = (list(&client).await, list(&client).await);
    client.close().await.unwrap();

    assert_eq!(outcomes.0, "ok");
    assert!(
        outcomes
            .1
            .contains("Rate limit exceeded for client: tools/list"),
        "{}",
        outcomes.1
    );
}

#[tokio::test]
async fn a_global_limit_ignores_the_client_id() {
    let (limiter, _) = bucket(2);
    let limiter = limiter
        .client_id(|message: &Message| message.method().to_owned())
        .global();
    let client = Client::connect(&FastMCP::new("s").middleware(limiter))
        .await
        .unwrap();

    let outcomes = (list(&client).await, list(&client).await);
    client.close().await.unwrap();

    assert_eq!(outcomes.0, "ok");
    assert!(
        outcomes.1.contains("Global rate limit exceeded"),
        "{}",
        outcomes.1
    );
}

#[tokio::test]
async fn the_refusal_reaches_a_client_of_a_masking_server() {
    let (limiter, _) = bucket(1);
    let mcp = FastMCP::new("s")
        .mask_error_details(true)
        .middleware(limiter);
    let client = Client::connect(&mcp).await.unwrap();

    let refused = list(&client).await;
    client.close().await.unwrap();

    assert!(
        refused.contains("Rate limit exceeded for client: global"),
        "{refused}"
    );
}

#[rstest]
#[case::slow(0.2, 1)]
#[case::one(1.0, 2)]
#[case::fractional(1.5, 3)]
#[case::fast(10.0, 20)]
fn the_default_burst_is_twice_the_rate_and_at_least_one(#[case] rate: f64, #[case] burst: u32) {
    assert_eq!(default_burst(rate), burst);
}

#[rstest]
#[case::zero(0.0)]
#[case::negative(-1.0)]
#[case::not_a_number(f64::NAN)]
#[case::infinite(f64::INFINITY)]
#[case::period_below_a_nanosecond(1e12)]
#[should_panic(expected = "requests_per_second")]
fn an_unusable_rate_is_refused(#[case] rate: f64) {
    let _ = RateLimitingMiddleware::new(rate);
}

#[test]
#[should_panic(expected = "burst")]
fn a_zero_burst_is_refused() {
    let _ = RateLimitingMiddleware::new(1.0).burst(0);
}

#[test]
fn the_state_of_idle_clients_is_dropped() {
    let clock = FakeRelativeClock::default();
    let quota = Quota::per_second(NonZeroU32::MIN);
    let buckets = TokenBuckets {
        limiter: RateLimiter::new(quota, DefaultKeyedStateStore::default(), clock.clone()),
        requests: AtomicU64::new(0),
    };
    for id in 0..255 {
        assert!(buckets.allow(&id.to_string()));
    }
    clock.advance(Duration::from_secs(2));

    // The 256th request sweeps the clients whose buckets have refilled.
    assert!(buckets.allow("last"));

    assert_eq!(buckets.limiter.len(), 1);
}

fn sliding(max: usize) -> Sliding {
    SlidingWindowRateLimitingMiddleware::new(max).window(Duration::from_secs(10))
}

#[tokio::test(start_paused = true)]
async fn the_window_slides_with_each_request() {
    let window = sliding(2);

    let mut outcomes = vec![window.allow("a"), window.allow("a"), window.allow("a")];
    tokio::time::advance(Duration::from_secs(5)).await;
    outcomes.push(window.allow("a"));
    tokio::time::advance(Duration::from_secs(6)).await;
    outcomes.push(window.allow("a"));

    assert_eq!(outcomes, [true, true, false, false, true]);
}

#[tokio::test(start_paused = true)]
async fn each_client_has_its_own_window() {
    let window = sliding(1);

    let outcomes = [window.allow("a"), window.allow("b"), window.allow("a")];

    assert_eq!(outcomes, [true, true, false]);
}

#[tokio::test(start_paused = true)]
async fn clients_with_no_request_in_the_window_are_forgotten() {
    let window = sliding(1);
    for id in 0..255 {
        window.allow(&id.to_string());
    }
    tokio::time::advance(Duration::from_secs(11)).await;

    window.allow("last");

    assert_eq!(window.clients.lock().unwrap().0.len(), 1);
}

#[tokio::test(start_paused = true)]
async fn a_request_over_the_window_is_refused_with_its_limit() {
    let window = SlidingWindowRateLimitingMiddleware::new(3);
    let client = Client::connect(&FastMCP::new("s").middleware(window))
        .await
        .unwrap();
    // `connect` made the first request, `server/discover`.

    let first = (list(&client).await, list(&client).await);
    let refused = list(&client).await;
    client.close().await.unwrap();

    assert_eq!(first, ("ok".to_owned(), "ok".to_owned()));
    assert!(
        refused
            .contains("Rate limit exceeded: 3 requests per 1 minutes for client: global (-32000)"),
        "{refused}"
    );
}

#[tokio::test(start_paused = true)]
async fn the_sliding_window_names_each_client() {
    let window = sliding(1).client_id(|message: &Message| message.method().to_owned());
    let client = Client::connect(&FastMCP::new("s").middleware(window))
        .await
        .unwrap();

    let outcomes = (list(&client).await, list(&client).await);
    client.close().await.unwrap();

    assert_eq!(outcomes.0, "ok");
    assert!(
        outcomes.1.contains("for client: tools/list"),
        "{}",
        outcomes.1
    );
}

#[rstest]
#[case::one_minute(Duration::from_secs(60), "1 minutes")]
#[case::two_minutes(Duration::from_secs(120), "2 minutes")]
#[case::seconds(Duration::from_secs(90), "90 seconds")]
#[case::fraction(Duration::from_millis(500), "0.5 seconds")]
fn the_window_is_written_in_minutes_when_it_is_whole(#[case] window: Duration, #[case] text: &str) {
    assert_eq!(window_text(window), text);
}

#[rstest]
#[case::no_requests(0, Duration::from_secs(1), "max_requests")]
#[case::no_window(1, Duration::ZERO, "window")]
#[should_panic(expected = "must")]
fn an_unusable_window_is_refused(
    #[case] max: usize,
    #[case] window: Duration,
    #[case] _word: &str,
) {
    let _ = SlidingWindowRateLimitingMiddleware::new(max).window(window);
}

#[test]
fn the_debug_output_names_the_limits() {
    let bucket = format!("{:?}", RateLimitingMiddleware::new(2.0));
    let window = format!("{:?}", SlidingWindowRateLimitingMiddleware::new(2));

    assert_eq!(
        (
            bucket.contains("rate: 2.0"),
            window.contains("max_requests: 2")
        ),
        (true, true)
    );
}
