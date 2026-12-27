use std::{
    pin::pin,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use fastmcp_auth::ssrf;
use futures::{FutureExt as _, future::join_all, poll};
use http::HeaderMap;
use rstest::rstest;
use serde_json::{Value, json};
use tokio::sync::Semaphore;

use super::{Family, KeySets, MAX_KEY_SETS, WAIT};
use crate::cimd::{
    clock::Clock,
    fetcher::{Pending, Transport},
    limits::{FetchSlots, Limits},
    testing::{FakeTransport, ManualClock, Reply},
};

const URI: &str = "https://keys.example.com/jwks.json";
const NOW: f64 = 1_700_000_000.0;

fn rsa(kid: &str) -> Value {
    json!({"kty": "RSA", "kid": kid, "n": "AQAB", "e": "AQAB"})
}

fn ec(kid: &str) -> Value {
    json!({"kty": "EC", "kid": kid, "crv": "P-256", "x": "AQAB", "y": "AQAB"})
}

fn key_sets(transport: Arc<dyn Transport>, clock: Clock, limits: Limits) -> KeySets {
    let timeout = Duration::from_secs(30);
    KeySets::new(transport, clock, timeout, limits, FetchSlots::default())
}

/// Key sets served by `transport` from a clock standing at `NOW`.
fn serving(transport: &Arc<FakeTransport>) -> (KeySets, ManualClock) {
    let clock = ManualClock::at(NOW);
    let sets = key_sets(transport.clone(), clock.clock(), Limits::default());
    (sets, clock)
}

fn fake(uri: &str, reply: Reply) -> Arc<FakeTransport> {
    let transport = Arc::new(FakeTransport::default());
    transport.serve(uri, reply);
    transport
}

/// A transport whose fetches never answer, which counts the fetches it
/// started and the ones not yet dropped.
#[derive(Debug, Default)]
struct Tarpit {
    started: AtomicUsize,
    live: Arc<AtomicUsize>,
    most_live: Arc<AtomicUsize>,
}

/// Counts a fetch as live until it is dropped.
struct Live(Arc<AtomicUsize>);

impl Drop for Live {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::SeqCst);
    }
}

impl Transport for Tarpit {
    fn get<'a>(&'a self, _: &'a str, _: &'a HeaderMap, _: &'a [u16]) -> Pending<'a> {
        self.started.fetch_add(1, Ordering::SeqCst);
        let now = self.live.fetch_add(1, Ordering::SeqCst) + 1;
        self.most_live.fetch_max(now, Ordering::SeqCst);
        let live = Live(self.live.clone());
        Box::pin(async move {
            let _live = live;
            std::future::pending().await
        })
    }
}

impl Tarpit {
    fn counts(&self) -> (usize, usize, usize) {
        (
            self.started.load(Ordering::SeqCst),
            self.live.load(Ordering::SeqCst),
            self.most_live.load(Ordering::SeqCst),
        )
    }
}

/// A fetch counts as tried when it starts, so callers that hang up at
/// once start one fetch, not one each.
#[tokio::test]
async fn callers_that_hang_up_start_one_fetch_and_leave_none_running() {
    let tarpit = Arc::new(Tarpit::default());
    let limits = Limits {
        max_fetches: 1,
        reserved_for_cached: 0,
        per_domain: 1,
        ..Limits::default()
    };
    let sets = key_sets(tarpit.clone(), Clock::system(), limits);
    let answered_at_once = (0..104)
        .filter_map(|n| sets.key(URI, &format!("k{n}"), Family::Rsa).now_or_never())
        .count();
    assert_eq!(
        (
            answered_at_once,
            tarpit.counts(),
            sets.running(),
            sets.inflight()
        ),
        (103, (1, 0, 1), 0, 0)
    );
}

#[tokio::test]
async fn concurrent_callers_share_one_fetch_of_a_key_set() {
    let gate = Arc::new(Semaphore::new(0));
    let document = json!({"keys": [rsa("r"), ec("e")]});
    let transport = fake(
        URI,
        Reply::Held(gate.clone(), Box::new(Reply::json(&document, &[]))),
    );
    let (sets, _clock) = serving(&transport);
    let callers = (0..104).map(|n| {
        let (kid, family) = if n % 2 == 0 {
            ("r", Family::Rsa)
        } else {
            ("e", Family::Ec)
        };
        sets.key(URI, kid, family)
    });
    let mut all = pin!(join_all(callers));
    assert!(poll!(&mut all).is_pending());
    gate.add_permits(1);
    let found = all.await;
    assert_eq!(
        (
            transport.requests().len(),
            found.iter().filter(|key| key.is_ok()).count()
        ),
        (1, 104)
    );
}

#[tokio::test]
async fn fetches_of_key_sets_are_limited_in_all_and_per_domain() {
    let tarpit = Arc::new(Tarpit::default());
    let limits = Limits {
        max_fetches: 2,
        reserved_for_cached: 0,
        per_domain: 1,
        ..Limits::default()
    };
    let sets = key_sets(tarpit.clone(), Clock::system(), limits);
    let mut first = pin!(sets.key("https://a.example.com/jwks", "k", Family::Rsa));
    assert!(poll!(&mut first).is_pending());
    let same_domain = sets
        .key("https://b.example.com/jwks", "k", Family::Rsa)
        .await;
    let mut second = pin!(sets.key("https://example.org/jwks", "k", Family::Rsa));
    assert!(poll!(&mut second).is_pending());
    let over_all = sets.key("https://example.net/jwks", "k", Family::Rsa).await;
    assert_eq!(
        (same_domain, over_all, tarpit.counts().0),
        (
            Err("Too many CIMD key sets from example.com are being fetched at once".to_owned()),
            Err("Too many CIMD key sets are being fetched at once".to_owned()),
            2
        )
    );
}

#[rstest]
#[case::cached("r", Family::Rsa, 0.0, Ok("r"), 1)]
#[case::after_an_hour("r", Family::Rsa, 3601.0, Ok("r"), 2)]
#[case::unknown_kid_soon(
    "x",
    Family::Rsa,
    10.0,
    Err("no matching fresh JWKS key; refresh available shortly"),
    1
)]
#[case::unknown_kid_later("x", Family::Rsa, 31.0, Err("key ID \"x\" not found in JWKS"), 2)]
#[case::other_family("r", Family::Ec, 31.0, Err("key ID \"r\" not found in JWKS"), 2)]
#[case::only_key_of_the_family("", Family::Ec, 0.0, Ok("e"), 1)]
#[tokio::test]
async fn a_key_set_is_fetched_again_after_an_hour_or_for_a_missing_key_after_30_seconds(
    #[case] kid: &str,
    #[case] family: Family,
    #[case] later: f64,
    #[case] expected: Result<&str, &str>,
    #[case] fetches: usize,
) {
    let transport = fake(URI, Reply::json(&json!({"keys": [rsa("r"), ec("e")]}), &[]));
    let (sets, clock) = serving(&transport);
    sets.key(URI, "r", Family::Rsa).await.unwrap();
    clock.advance(later);
    let found = sets.key(URI, kid, family).await;
    let kid_of = |key: serde_json::Map<String, Value>| key["kid"].as_str().unwrap().to_owned();
    assert_eq!(
        (found.map(kid_of), transport.requests().len()),
        (expected.map(str::to_owned).map_err(str::to_owned), fetches)
    );
}

#[rstest]
#[case::several_without_a_kid(json!({"keys": [rsa("a"), rsa("b")]}), "multiple keys in JWKS but no key ID (kid) in token")]
#[case::none(json!({"keys": []}), "no keys found in JWKS")]
#[case::no_keys_member(json!({}), "no keys found in JWKS")]
#[case::keys_not_a_list(json!({"keys": 5}), "failed to process JWKS: keys is not a list")]
#[case::not_an_object(json!([]), "failed to process JWKS: the document is not an object")]
#[tokio::test]
async fn a_key_set_without_one_key_for_the_token_says_why(
    #[case] document: Value,
    #[case] expected: &str,
) {
    let transport = fake(URI, Reply::json(&document, &[]));
    let (sets, _clock) = serving(&transport);
    assert_eq!(
        sets.key(URI, "", Family::Rsa).await,
        Err(expected.to_owned())
    );
}

#[rstest]
#[case::not_found(Reply::status(404, &[]), "failed to fetch JWKS: HTTP 404")]
#[case::refused(Reply::Fail(ssrf::Error::Limited("busy".to_owned())), "failed to fetch JWKS: busy")]
#[case::not_json(Reply::Respond(200, Vec::new(), b"{".to_vec()), "invalid JWKS JSON: EOF while parsing an object at line 1 column 1")]
#[tokio::test]
async fn a_failed_fetch_is_not_tried_again_for_30_seconds(
    #[case] reply: Reply,
    #[case] expected: &str,
) {
    let transport = fake(URI, reply);
    let (sets, clock) = serving(&transport);
    let failed = sets.key(URI, "k", Family::Rsa).await;
    clock.advance(29.0);
    let soon = sets.key(URI, "k", Family::Rsa).await;
    clock.advance(2.0);
    sets.key(URI, "k", Family::Rsa).await.unwrap_err();
    assert_eq!(
        (failed, soon, transport.requests().len()),
        (
            Err(expected.to_owned()),
            Err("no matching fresh JWKS key; refresh available shortly".to_owned()),
            2
        )
    );
}

#[tokio::test]
async fn a_failed_refresh_keeps_the_keys_it_had() {
    let transport = fake(URI, Reply::json(&json!({"keys": [rsa("r")]}), &[]));
    transport.serve(URI, Reply::status(500, &[]));
    let (sets, clock) = serving(&transport);
    sets.key(URI, "r", Family::Rsa).await.unwrap();
    clock.advance(31.0);
    sets.key(URI, "x", Family::Rsa).await.unwrap_err();
    let kept = sets.key(URI, "r", Family::Rsa).await;
    assert!(kept.is_ok());
}

#[tokio::test(start_paused = true)]
async fn a_key_set_that_never_arrives_times_out() {
    let sets = key_sets(fake(URI, Reply::Hang), Clock::system(), Limits::default());
    assert_eq!(
        sets.key(URI, "k", Family::Rsa).await,
        Err(format!(
            "failed to fetch JWKS: no answer within 30s from {URI}"
        ))
    );
}

#[tokio::test]
async fn the_least_recently_used_key_set_goes_first_when_too_many_are_kept() {
    let transport = Arc::new(FakeTransport::default());
    let uri = |n: usize| format!("https://keys{n}.example.com/jwks");
    for n in 0..=MAX_KEY_SETS {
        transport.serve(&uri(n), Reply::json(&json!({"keys": [rsa("r")]}), &[]));
    }
    let (sets, _clock) = serving(&transport);
    for n in 0..MAX_KEY_SETS {
        sets.key(&uri(n), "r", Family::Rsa).await.unwrap();
    }
    sets.key(&uri(0), "r", Family::Rsa).await.unwrap();
    sets.key(&uri(MAX_KEY_SETS), "r", Family::Rsa)
        .await
        .unwrap();
    assert_eq!(
        (
            sets.cached(),
            sets.is_cached(&uri(0)),
            sets.is_cached(&uri(1))
        ),
        (MAX_KEY_SETS, true, false)
    );
}

#[rstest]
#[case::rs256("RS256", Family::Rsa)]
#[case::ps512("PS512", Family::Rsa)]
#[case::es256("ES256", Family::Ec)]
fn an_algorithm_names_the_type_of_its_key(#[case] alg: &str, #[case] family: Family) {
    assert_eq!(Family::of(alg), family);
}

/// Key sets and documents share one manager's fetches, so a domain whose
/// document fetches hold its share cannot start a key set fetch as well.
#[tokio::test]
async fn a_key_set_fetch_counts_against_the_document_fetches_of_its_domain() {
    let (limits, slots) = (Limits::default(), FetchSlots::default());
    let _documents: Vec<_> = (0..limits.per_domain)
        .map(|_| {
            slots
                .take(&limits, "example.com", false, "documents")
                .unwrap()
        })
        .collect();
    let transport = fake(URI, Reply::json(&json!({"keys": [rsa("a")]}), &[]));
    let timeout = Duration::from_secs(30);
    let sets = KeySets::new(transport.clone(), Clock::system(), timeout, limits, slots);

    let refused = sets.key(URI, "a", Family::Rsa).await;

    let busy = "Too many CIMD key sets from example.com are being fetched at once";
    assert_eq!(
        (refused, transport.requests().len()),
        (Err(busy.to_owned()), 0)
    );
}

#[tokio::test]
async fn a_fetch_whose_callers_hung_up_is_tried_again_after_30_seconds() {
    let tarpit = Arc::new(Tarpit::default());
    let clock = ManualClock::at(NOW);
    let sets = key_sets(tarpit.clone(), clock.clock(), Limits::default());
    let first = sets.key(URI, "k", Family::Rsa).now_or_never();
    let soon = sets.key(URI, "k", Family::Rsa).now_or_never();
    clock.advance(30.0);
    let later = sets.key(URI, "k", Family::Rsa).now_or_never();

    assert_eq!(
        (first, soon, later, tarpit.counts().0),
        (None, Some(Err(WAIT.to_owned())), None, 2)
    );
}
