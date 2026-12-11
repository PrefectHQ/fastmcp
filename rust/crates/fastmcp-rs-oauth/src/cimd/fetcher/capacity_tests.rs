//! What the fetcher does when fetches run out or fail: it serves a cached
//! document stale, keeps fetches for refreshes of cached documents, and
//! limits the fetches against one registrable domain.

use std::{sync::Arc, time::Duration};

use fastmcp_auth::ssrf;
use rstest::rstest;
use serde_json::json;

use super::{
    DocumentFetcher, FetchError, Slot,
    tests::{URL, client_name, document, fetcher, fetcher_with},
};
use crate::cimd::{
    limits::Limits,
    testing::{FakeTransport, Reply},
};

/// A document served at `url` that stays fresh for a minute.
fn minute_long(url: &str) -> Reply {
    let doc = json!({"client_id": url, "client_name": "Example", "redirect_uris": ["http://localhost/cb"]});
    Reply::json(&doc, &[("cache-control", "max-age=60")])
}

/// Starts fetches of `urls`, whose servers never answer, and waits until
/// the transport has seen `seen` requests in all.
async fn hold(
    fetcher: &Arc<DocumentFetcher>,
    transport: &FakeTransport,
    urls: &[&str],
    seen: usize,
) {
    for url in urls {
        transport.serve(url, Reply::Hang);
        let fetcher = fetcher.clone();
        let url = (*url).to_owned();
        tokio::spawn(async move { fetcher.fetch(&url).await });
    }
    transport.received(seen).await;
}

#[rstest]
#[case::failed(Reply::Fail(ssrf::Error::Fetch("down".to_owned())), 2)]
#[case::refused_by_the_address_limit(Reply::Fail(ssrf::Error::Limited("busy".to_owned())), 3)]
#[tokio::test]
async fn a_stale_document_is_served_when_its_refresh_fails(
    #[case] failure: Reply,
    #[case] requests_after_a_second_use: usize,
) {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(URL, minute_long(URL));
    transport.serve(URL, failure);
    client_name(&fetcher).await.unwrap();
    clock.advance(61.0);

    let refreshed = client_name(&fetcher).await;
    let again = client_name(&fetcher).await;

    // A failure is not retried for 30 seconds; a refusal is retried at once.
    assert_eq!(
        (refreshed, again, transport.requests().len()),
        (
            Ok(Some("Example".to_owned())),
            Ok(Some("Example".to_owned())),
            requests_after_a_second_use
        )
    );
}

#[tokio::test]
async fn a_stale_document_is_fetched_again_thirty_seconds_after_a_failure() {
    let (fetcher, transport, clock) = fetcher();
    transport.serve(URL, minute_long(URL));
    transport.serve(URL, Reply::Fail(ssrf::Error::Fetch("down".to_owned())));
    transport.serve(URL, Reply::json(&json!({"client_id": URL, "client_name": "Renamed", "redirect_uris": ["http://localhost/cb"]}), &[]));
    client_name(&fetcher).await.unwrap();
    clock.advance(61.0);
    client_name(&fetcher).await.unwrap();
    clock.advance(30.0);

    let renamed = client_name(&fetcher).await;

    assert_eq!(
        (renamed, transport.requests().len()),
        (Ok(Some("Renamed".to_owned())), 3)
    );
}

#[rstest]
#[case::past_the_staleness_limit("max-age=60", 60.0 + 100.0)]
#[case::no_cache("no-cache", 1.0)]
#[tokio::test]
async fn a_document_that_may_not_be_served_stale_fails_with_its_refresh(
    #[case] cache_control: &str,
    #[case] later: f64,
) {
    let (fetcher, transport, clock) = fetcher_with(Limits {
        max_staleness: Duration::from_secs(100),
        ..Limits::default()
    });
    transport.serve(
        URL,
        Reply::json(&document(), &[("cache-control", cache_control)]),
    );
    transport.serve(URL, Reply::Fail(ssrf::Error::Fetch("down".to_owned())));
    client_name(&fetcher).await.unwrap();
    clock.advance(later);

    let refreshed = client_name(&fetcher).await;

    assert_eq!(refreshed, Err(FetchError::new("down")));
    assert!(matches!(fetcher.cached(URL), Some(Slot::Failed { .. })));
}

#[tokio::test]
async fn a_refusal_for_capacity_is_not_remembered_as_a_failure() {
    let (fetcher, transport, _) = fetcher();
    transport.serve(URL, Reply::Fail(ssrf::Error::Limited("busy".to_owned())));
    transport.serve(URL, Reply::json(&document(), &[]));

    let refused = client_name(&fetcher).await;
    let cached = fetcher.cached(URL).is_some();
    let retried = client_name(&fetcher).await;

    assert_eq!(
        (refused, cached, retried),
        (
            Err(FetchError::new("busy")),
            false,
            Ok(Some("Example".to_owned()))
        )
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_cached_document_is_served_stale_when_every_fetch_is_taken() {
    let (fetcher, transport, clock) = fetcher_with(Limits {
        max_fetches: 1,
        reserved_for_cached: 0,
        ..Limits::default()
    });
    let fetcher = Arc::new(fetcher);
    transport.serve(URL, minute_long(URL));
    client_name(&fetcher).await.unwrap();
    clock.advance(61.0);
    hold(
        &fetcher,
        &transport,
        &["https://slow.example.org/c.json"],
        2,
    )
    .await;

    let stale = client_name(&fetcher).await;

    assert_eq!(
        (stale, transport.requests().len()),
        (Ok(Some("Example".to_owned())), 2)
    );
}

#[tokio::test(flavor = "current_thread")]
async fn reserved_fetches_go_only_to_refreshes_of_cached_documents() {
    let (fetcher, transport, clock) = fetcher_with(Limits {
        max_fetches: 2,
        reserved_for_cached: 1,
        ..Limits::default()
    });
    let fetcher = Arc::new(fetcher);
    let known = "https://known.example.net/c.json";
    transport.serve(known, minute_long(known));
    transport.serve(known, Reply::json(&json!({"client_id": known, "client_name": "Refreshed", "redirect_uris": ["http://localhost/cb"]}), &[]));
    fetcher.fetch(known).await.unwrap();
    clock.advance(61.0);
    hold(
        &fetcher,
        &transport,
        &["https://slow.example.org/c.json"],
        2,
    )
    .await;

    let new = fetcher.fetch("https://new.example.com/c.json").await;
    let refreshed = fetcher
        .fetch(known)
        .await
        .map(|doc| doc.client_name.clone());

    assert_eq!(
        (new, refreshed),
        (
            Err(FetchError::new(
                "Too many new CIMD documents are being fetched at once"
            )),
            Ok(Some("Refreshed".to_owned()))
        )
    );
}

#[tokio::test(flavor = "current_thread")]
async fn one_registrable_domain_gets_only_its_share_of_fetches() {
    let (fetcher, transport, _) = fetcher_with(Limits {
        per_domain: 2,
        ..Limits::default()
    });
    let fetcher = Arc::new(fetcher);
    let held = [
        "https://h1.attacker.example.org/c.json",
        "https://h2.attacker.example.org/c.json",
    ];
    hold(&fetcher, &transport, &held, 2).await;
    transport.serve(URL, Reply::json(&document(), &[]));

    let third = fetcher
        .fetch("https://h3.attacker.example.org/c.json")
        .await;
    let elsewhere = client_name(&fetcher).await;

    assert_eq!(
        (third, elsewhere),
        (
            Err(FetchError::new(
                "Too many CIMD documents from example.org are being fetched at once"
            )),
            Ok(Some("Example".to_owned()))
        )
    );
}
