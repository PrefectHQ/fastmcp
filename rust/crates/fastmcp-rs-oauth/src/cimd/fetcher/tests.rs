use std::{sync::Arc, time::Duration};

use fastmcp_auth::ssrf;
use rstest::rstest;
use serde_json::{Value, json};
use tokio::sync::Semaphore;

use super::{DocumentFetcher, FetchError, check_jwks_uri};
use crate::cimd::limits::{FetchSlots, Limits};
use crate::cimd::testing::{FakeTransport, Logs, ManualClock, Reply, Request};

pub(super) const URL: &str = "https://client.example.com/oauth/metadata.json";
const HOUR: Duration = Duration::from_secs(3600);

pub(super) fn document() -> Value {
    json!({"client_id": URL, "client_name": "Example", "redirect_uris": ["http://localhost:*/callback"]})
}

/// A fetcher over a fake transport and a clock at 1000 seconds, with
/// `limits`.
pub(super) fn fetcher_with(limits: Limits) -> (DocumentFetcher, Arc<FakeTransport>, ManualClock) {
    let transport = Arc::new(FakeTransport::default());
    let clock = ManualClock::at(1000.0);
    let fetcher = DocumentFetcher::new(
        transport.clone(),
        clock.clock(),
        1000,
        HOUR,
        Duration::from_secs(30),
        limits,
    );
    (fetcher, transport, clock)
}

/// A fetcher that runs at most `max_fetches` fetches at once, none of
/// them reserved.
fn limited_fetcher(max_fetches: usize) -> (DocumentFetcher, Arc<FakeTransport>, ManualClock) {
    fetcher_with(Limits {
        max_fetches,
        reserved_for_cached: 0,
        ..Limits::default()
    })
}

pub(super) fn fetcher() -> (DocumentFetcher, Arc<FakeTransport>, ManualClock) {
    fetcher_with(Limits::default())
}

fn request(headers: &[(&str, &str)], statuses: &[u16]) -> Request {
    Request {
        url: URL.to_owned(),
        headers: headers
            .iter()
            .map(|(n, v)| ((*n).to_owned(), (*v).to_owned()))
            .collect(),
        statuses: statuses.to_vec(),
    }
}

pub(super) async fn client_name(fetcher: &DocumentFetcher) -> Result<Option<String>, FetchError> {
    fetcher.fetch(URL).await.map(|doc| doc.client_name.clone())
}

/// Whether the fetcher accepts the record's document served at the
/// vectors' URL, which Python accepts when the document is valid and its
/// `client_id` matches the URL.
async fn accepts(record: &Value) -> bool {
    let (fetcher, transport, _) = fetcher();
    transport.serve(URL, Reply::json(&record["document"], &[]));
    fetcher.fetch(URL).await.is_ok()
}

#[tokio::test]
async fn every_document_vector_is_accepted_as_python_accepts_it() {
    let golden: Value =
        serde_json::from_str(include_str!("../../../tests/golden/cimd.json")).unwrap();
    let mut mismatches = Vec::new();
    for record in golden["documents"].as_array().unwrap() {
        let python = record["valid"] == true && record["matches_url"] == true;
        if accepts(record).await != python {
            mismatches.push(record["name"].clone());
        }
    }
    assert_eq!(mismatches, Vec::<Value>::new());
}

#[tokio::test]
async fn a_fresh_document_is_served_from_the_cache() {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(
        URL,
        Reply::json(&document(), &[("cache-control", "max-age=60")]),
    );
    client_name(&fetcher).await.unwrap();
    clock.advance(59.0);
    let second = client_name(&fetcher).await;
    assert_eq!(
        (second, transport.requests().len()),
        (Ok(Some("Example".to_owned())), 1)
    );
}

#[tokio::test]
async fn a_stale_document_is_revalidated_with_its_validators() {
    let (fetcher, transport, clock) = fetcher();
    let validators = [
        ("cache-control", "max-age=60"),
        ("etag", "\"v1\""),
        ("last-modified", "Tue, 14 Nov 2023 22:00:00 GMT"),
    ];
    transport.serve(URL, Reply::json(&document(), &validators));
    transport.serve(URL, Reply::status(304, &[]));
    client_name(&fetcher).await.unwrap();
    clock.advance(60.0);
    let second = client_name(&fetcher).await;
    let conditional = request(
        &[
            ("if-none-match", "\"v1\""),
            ("if-modified-since", "Tue, 14 Nov 2023 22:00:00 GMT"),
        ],
        &[200, 304],
    );
    assert_eq!(
        (second, transport.requests()),
        (
            Ok(Some("Example".to_owned())),
            vec![request(&[], &[200]), conditional]
        )
    );
}

#[tokio::test]
async fn a_304_without_caching_headers_restarts_the_cached_lifetime() {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(
        URL,
        Reply::json(
            &document(),
            &[("cache-control", "max-age=60"), ("etag", "\"v1\"")],
        ),
    );
    transport.serve(URL, Reply::status(304, &[]));
    client_name(&fetcher).await.unwrap();
    clock.advance(100.0);
    client_name(&fetcher).await.unwrap();
    clock.advance(59.0);
    client_name(&fetcher).await.unwrap();
    assert_eq!(transport.requests().len(), 2);
}

#[tokio::test]
async fn a_304_with_its_own_lifetime_uses_it() {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(
        URL,
        Reply::json(
            &document(),
            &[("cache-control", "max-age=60"), ("etag", "\"v1\"")],
        ),
    );
    transport.serve(URL, Reply::status(304, &[("cache-control", "max-age=10")]));
    client_name(&fetcher).await.unwrap();
    clock.advance(60.0);
    client_name(&fetcher).await.unwrap();
    clock.advance(10.0);
    client_name(&fetcher).await.unwrap();
    assert_eq!(transport.requests().len(), 3);
}

#[tokio::test]
async fn a_304_that_says_no_store_drops_the_cached_document() {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(
        URL,
        Reply::json(
            &document(),
            &[("cache-control", "max-age=60"), ("etag", "\"v1\"")],
        ),
    );
    transport.serve(URL, Reply::status(304, &[("cache-control", "no-store")]));
    transport.serve(URL, Reply::json(&document(), &[]));
    client_name(&fetcher).await.unwrap();
    clock.advance(60.0);
    let revalidated = client_name(&fetcher).await;
    client_name(&fetcher).await.unwrap();
    assert_eq!(
        (revalidated, transport.requests()[2].clone()),
        (Ok(Some("Example".to_owned())), request(&[], &[200]))
    );
}

#[rstest]
#[case::no_store("no-store", 3)]
#[case::no_cache("no-cache", 3)]
#[case::cacheable("max-age=60", 1)]
#[tokio::test]
async fn caching_directives_decide_how_often_the_document_is_fetched(
    #[case] cache_control: &str,
    #[case] fetches: usize,
) {
    let (fetcher, transport, _) = fetcher();
    transport.serve(
        URL,
        Reply::json(&document(), &[("cache-control", cache_control)]),
    );
    for _ in 0..3 {
        client_name(&fetcher).await.unwrap();
    }
    assert_eq!(transport.requests().len(), fetches);
}

#[rstest]
#[case::refused(Reply::Fail(ssrf::Error::Unsafe("URL must use HTTPS, got: http".to_owned())), "URL must use HTTPS, got: http")]
#[case::failed(Reply::Fail(ssrf::Error::Fetch("HTTP 404 fetching x".to_owned())), "HTTP 404 fetching x")]
#[case::unexpected_304(Reply::status(304, &[]), "CIMD server returned 304 Not Modified without cached document")]
#[case::not_json(Reply::Respond(200, vec![], b"<html>".to_vec()), "CIMD document is not valid JSON: expected value at line 1 column 1")]
#[case::other_client(Reply::json(&json!({"client_id": "https://other.example.com/m", "redirect_uris": ["http://localhost/cb"]}), &[]), "CIMD client_id mismatch: document says 'https://other.example.com/m' but was fetched from 'https://client.example.com/oauth/metadata.json'")]
#[case::private_jwks(Reply::json(&json!({"client_id": URL, "redirect_uris": ["http://localhost/cb"], "jwks_uri": "https://10.0.0.1/jwks"}), &[]), "CIMD jwks_uri failed SSRF validation: URL names a blocked IP address")]
#[tokio::test]
async fn a_document_that_cannot_be_used_is_an_error(#[case] reply: Reply, #[case] expected: &str) {
    let (fetcher, transport, _) = fetcher();
    transport.serve(URL, reply);
    assert_eq!(fetcher.fetch(URL).await.unwrap_err().to_string(), expected);
}

#[tokio::test]
async fn a_client_id_may_differ_from_the_url_by_trailing_slashes() {
    let (fetcher, transport, _) = fetcher();
    let url = "https://client.example.com/oauth/";
    transport.serve(url, Reply::json(&json!({"client_id": "https://client.example.com/oauth//", "redirect_uris": ["http://localhost/cb"]}), &[]));
    assert!(fetcher.fetch(url).await.is_ok());
}

#[tokio::test(start_paused = true)]
async fn a_fetch_that_never_answers_times_out() {
    let (fetcher, transport, _) = fetcher();
    transport.serve(URL, Reply::Hang);
    let error = fetcher.fetch(URL).await.unwrap_err();
    assert_eq!(
        error.to_string(),
        format!("Overall timeout exceeded: {URL}")
    );
}

#[tokio::test]
async fn a_failure_is_answered_from_the_cache_for_thirty_seconds() {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(URL, Reply::Fail(ssrf::Error::Fetch("down".to_owned())));
    transport.serve(URL, Reply::json(&document(), &[]));
    let first = fetcher.fetch(URL).await.unwrap_err();
    clock.advance(29.0);
    let remembered = fetcher.fetch(URL).await.unwrap_err();
    let requests_then = transport.requests().len();
    clock.advance(1.0);
    let retried = client_name(&fetcher).await;
    assert_eq!(
        (first.clone(), remembered, requests_then, retried),
        (
            first,
            FetchError::new("down"),
            1,
            Ok(Some("Example".to_owned()))
        )
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_requests_for_one_url_share_one_fetch() {
    let (fetcher, transport, _) = fetcher();
    let gate = Arc::new(Semaphore::new(0));
    transport.serve(
        URL,
        Reply::Held(gate.clone(), Box::new(Reply::json(&document(), &[]))),
    );
    let fetcher = Arc::new(fetcher);
    let tasks: Vec<_> = (0..8)
        .map(|_| {
            tokio::spawn({
                let fetcher = fetcher.clone();
                async move { client_name(&fetcher).await }
            })
        })
        .collect();
    transport.received(1).await;
    gate.add_permits(1);
    let mut names = Vec::new();
    for task in tasks {
        names.push(task.await.unwrap());
    }
    assert_eq!(
        (names, transport.requests().len(), fetcher.inflight()),
        (vec![Ok(Some("Example".to_owned())); 8], 1, 0)
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_caller_that_hangs_up_does_not_cancel_the_fetch() {
    let (fetcher, transport, _) = fetcher();
    let gate = Arc::new(Semaphore::new(0));
    transport.serve(
        URL,
        Reply::Held(gate.clone(), Box::new(Reply::json(&document(), &[]))),
    );
    let fetcher = Arc::new(fetcher);
    let caller = tokio::spawn({
        let fetcher = fetcher.clone();
        async move { client_name(&fetcher).await }
    });
    transport.received(1).await;
    caller.abort();
    let hung_up = caller.await.unwrap_err().is_cancelled();
    gate.add_permits(1);
    let later = client_name(&fetcher).await;
    assert_eq!(
        (
            hung_up,
            later,
            transport.requests().len(),
            fetcher.inflight()
        ),
        (true, Ok(Some("Example".to_owned())), 1, 0)
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_fetch_past_the_limit_is_refused_without_fetching() {
    let (fetcher, transport, _) = limited_fetcher(1);
    transport.serve(URL, Reply::Hang);
    let fetcher = Arc::new(fetcher);
    let _first = tokio::spawn({
        let fetcher = fetcher.clone();
        async move { client_name(&fetcher).await }
    });
    transport.received(1).await;
    let refused = fetcher.fetch("https://other.example.com/m").await;
    let cached = fetcher.cached("https://other.example.com/m").is_some();
    let expected = FetchError::new("Too many CIMD documents are being fetched at once");
    assert_eq!(
        (refused, transport.requests().len(), cached),
        (Err(expected), 1, false)
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_valid_document_is_logged() {
    let (logs, _guard) = Logs::capture();
    let (fetcher, transport, _) = fetcher();
    transport.serve(URL, Reply::json(&document(), &[]));
    client_name(&fetcher).await.unwrap();
    let expected = format!(
        "CIMD document fetched and validated client_id={URL:?} client_name=Some(\"Example\")"
    );
    assert_eq!(logs.messages(), [expected]);
}

#[tokio::test]
async fn the_ssrf_fetcher_refuses_a_loopback_document() {
    let transport = Arc::new(ssrf::Fetcher::new().require_path(true));
    let fetcher = DocumentFetcher::new(
        transport,
        ManualClock::at(0.0).clock(),
        10,
        HOUR,
        Duration::from_secs(30),
        Limits::default(),
    );
    let error = fetcher
        .fetch("https://127.0.0.1/client.json")
        .await
        .unwrap_err();
    assert!(
        error
            .to_string()
            .starts_with("URL resolves to blocked IP address(es): ['127.0.0.1']"),
        "{error}"
    );
}

#[rstest]
#[case::https_name("https://keys.example.com/jwks.json", Ok(()))]
#[case::public_address("https://8.8.8.8/jwks.json", Ok(()))]
#[case::http(
    "http://keys.example.com/jwks.json",
    Err("URL must use HTTPS, got: http")
)]
#[case::port_zero(
    "https://keys.example.com:0/jwks.json",
    Err("Invalid URL: port 0 is not valid")
)]
#[case::private_v4("https://192.168.1.1/jwks.json", Err("URL names a blocked IP address"))]
#[case::loopback_v6("https://[::1]/jwks.json", Err("URL names a blocked IP address"))]
#[case::unparsable("not a url", Err("URL must use HTTPS, got: "))]
fn a_jwks_uri_is_checked_before_any_fetch(#[case] uri: &str, #[case] expected: Result<(), &str>) {
    let expected = expected
        .map_err(|reason| FetchError(format!("CIMD jwks_uri failed SSRF validation: {reason}")));
    assert_eq!(check_jwks_uri(uri), expected);
}

/// A fetcher whose cache holds three documents, after three other
/// documents that say they stay fresh for a day have filled it.
async fn fetcher_with_a_full_cache() -> (DocumentFetcher, Arc<FakeTransport>) {
    let transport = Arc::new(FakeTransport::default());
    let clock = ManualClock::at(1000.0);
    let fetcher = DocumentFetcher::new(
        transport.clone(),
        clock.clock(),
        3,
        HOUR,
        Duration::from_secs(30),
        Limits::default(),
    );
    for i in 0..3 {
        let url = format!("https://attacker.example/c{i}.json");
        let doc = json!({"client_id": url, "redirect_uris": ["http://localhost/cb"]});
        let reply = Reply::json(&doc, &[("cache-control", "max-age=86400")]);
        transport.serve(&url, reply);
        fetcher.fetch(&url).await.unwrap();
    }
    (fetcher, transport)
}

#[tokio::test]
async fn a_full_cache_makes_room_for_a_new_document() {
    let (fetcher, transport) = fetcher_with_a_full_cache().await;
    transport.serve(
        URL,
        Reply::json(&document(), &[("cache-control", "max-age=60")]),
    );

    for _ in 0..5 {
        fetcher.fetch(URL).await.unwrap();
    }

    let requests = transport.requests().iter().filter(|r| r.url == URL).count();
    assert_eq!(requests, 1);
}

/// Documents and key sets share one manager's fetches, so a domain whose
/// key set fetches hold its share cannot start a document fetch as well.
#[tokio::test]
async fn a_document_fetch_counts_against_the_key_set_fetches_of_its_domain() {
    let (fetcher, transport, _) = fetcher();
    transport.serve(URL, Reply::json(&document(), &[]));
    let limits = Limits::default();
    let slots: FetchSlots = fetcher.slots();
    let _key_sets: Vec<_> = (0..limits.per_domain)
        .map(|_| {
            slots
                .take(&limits, "example.com", false, "key sets")
                .unwrap()
        })
        .collect();

    let refused = fetcher.fetch(URL).await;

    let busy = "Too many CIMD documents from example.com are being fetched at once";
    assert_eq!(
        (refused, transport.requests().len()),
        (Err(FetchError::new(busy)), 0)
    );
}

/// Fetches `count` documents from names under `attacker.example`.
async fn flood(fetcher: &DocumentFetcher, transport: &FakeTransport, count: usize) {
    for i in 0..count {
        let url = format!("https://h{i}.attacker.example/c.json");
        let doc = json!({"client_id": url, "redirect_uris": ["http://localhost/cb"]});
        transport.serve(&url, Reply::json(&doc, &[]));
        fetcher.fetch(&url).await.unwrap();
    }
}

/// A flood of documents from one domain takes at most its domain's share
/// of the cache, so it cannot push out another client's document.
#[tokio::test]
async fn a_flood_from_one_domain_leaves_other_documents_cached() {
    let transport = Arc::new(FakeTransport::default());
    let clock = ManualClock::at(1000.0).clock();
    let timeout = Duration::from_secs(30);
    let fetcher = DocumentFetcher::new(
        transport.clone(),
        clock,
        32,
        HOUR,
        timeout,
        Limits::default(),
    );
    transport.serve(URL, Reply::json(&document(), &[]));
    fetcher.fetch(URL).await.unwrap();
    flood(&fetcher, &transport, 40).await;

    fetcher.fetch(URL).await.unwrap();

    let requests = transport.requests().iter().filter(|r| r.url == URL).count();
    assert_eq!(requests, 1);
}
