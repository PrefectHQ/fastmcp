//! The Redis store, against a real Redis server; see `support` for which.
//! `tests/testdata/python-redis.json` holds what Python's Redis store
//! wrote, plain and through `FernetEncryptionWrapper`;
//! `interop/store_python.py` writes it.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod support;

use std::time::{Duration, UNIX_EPOCH};

use fastmcp::store::{ManualClock, Store, StoreError, Ttl, testing::check_store};
use fastmcp_store_encrypted::EncryptedStore;
use fastmcp_store_redis::RedisStore;
use redis::AsyncCommands;
use serde_json::{Map, Value, json};
use support::{connection, redis_url, unique};

/// A clock stopped at the time the golden entries were written at.
fn noon_clock() -> ManualClock {
    ManualClock::new(UNIX_EPOCH + Duration::from_hours(499_140))
}

fn object(value: Value) -> Map<String, Value> {
    let Value::Object(object) = value else {
        unreachable!("the tests store objects")
    };
    object
}

#[tokio::test(flavor = "multi_thread")]
async fn the_redis_store_passes_the_store_checks() {
    let Some(url) = redis_url() else { return };
    let store = RedisStore::connect(&url).await.unwrap();
    let connection = connection(&url).await;
    check_store(|clock| RedisStore::new(connection.clone()).with_clock(clock)).await;
    assert_eq!(format!("{store:?}"), "RedisStore { .. }");
}

/// `tests/testdata/python-redis.json`: the Redis keys Python wrote, each
/// with its value and the expiry Python set, under `plain` and `encrypted`.
fn python_redis() -> Value {
    serde_json::from_str(include_str!("testdata/python-redis.json")).unwrap()
}

/// Sets each key of `keys` from the golden file in Redis, under a
/// collection name prefixed with `prefix`, so that runs at the same time
/// do not share keys.  The store does not read the collection and key
/// recorded in the document.
async fn load(url: &str, keys: &Value, prefix: &str) {
    let mut connection = connection(url).await;
    for (redis_key, entry) in keys.as_object().unwrap() {
        let value = entry["value"].as_str().unwrap();
        let _: () = connection
            .set(format!("{prefix}{redis_key}"), value)
            .await
            .unwrap();
    }
}

#[tokio::test]
async fn reads_what_python_wrote() {
    let Some(url) = redis_url() else { return };
    let prefix = unique();
    load(&url, &python_redis()["plain"], &prefix).await;
    let store = RedisStore::connect(&url)
        .await
        .unwrap()
        .with_clock(noon_clock());
    let clients = format!("{prefix}mcp-oauth-proxy-clients");
    let client = store
        .get(
            &clients,
            "https://claude.ai/oauth/claude-code-client-metadata",
        )
        .await
        .unwrap()
        .unwrap();
    assert_eq!(client["scope"], "read write");
    let token = store
        .get(&format!("{prefix}mcp-upstream-tokens"), "a1b2c3")
        .await
        .unwrap()
        .unwrap();
    assert_eq!(token["access_token"], "at-ключ");
    assert_eq!(store.get(&clients, "expired").await.unwrap(), None);
}

#[tokio::test]
async fn reads_what_python_encrypted() {
    let Some(url) = redis_url() else { return };
    let golden = python_redis();
    let prefix = unique();
    load(&url, &golden["encrypted"], &prefix).await;
    let redis = RedisStore::connect(&url)
        .await
        .unwrap()
        .with_clock(noon_clock());
    let store = EncryptedStore::new(redis, golden["storage_key"].as_str().unwrap()).unwrap();
    let tokens = format!("{prefix}mcp-upstream-tokens");
    let token = store.get(&tokens, "a1b2c3").await.unwrap().unwrap();
    assert_eq!(token["nested"], json!({"list": [1, 2.5, null, true]}));
    let unencrypted = store.get(&tokens, "unencrypted").await.unwrap();
    assert_eq!(unencrypted, Some(object(json!({"plain": true}))));
    let plain = store
        .get(&format!("{prefix}plain_collection"), "plain_key")
        .await
        .unwrap();
    assert_eq!(plain, Some(object(json!({"n": 1}))));
}

#[tokio::test]
async fn writes_pythons_document() {
    let Some(url) = redis_url() else { return };
    let collection = unique();
    let store = RedisStore::connect(&url)
        .await
        .unwrap()
        .with_clock(noon_clock());
    let value = object(json!({"a": "ключ"}));
    store
        .put(&collection, "k", value, Ttl::After(Duration::from_secs(60)))
        .await
        .unwrap();
    let mut connection = connection(&url).await;
    let redis_key = format!("{collection}::k");
    let document: String = connection.get(&redis_key).await.unwrap();
    let want = json!({
        "collection": collection,
        "created_at": "2026-12-10T12:00:00.000000+00:00",
        "expires_at": "2026-12-10T12:01:00.000000+00:00",
        "key": "k",
        "value": {"a": "ключ"},
        "version": 1,
    });
    assert_eq!(serde_json::from_str::<Value>(&document).unwrap(), want);
    let ttl: i64 = connection.ttl(&redis_key).await.unwrap();
    assert_eq!(ttl, 60);
}

/// py-key-value writes the whole seconds left, with a floor of one.  The
/// clock here does not move between building the entry and writing it, so
/// a whole number of seconds stays whole.
#[tokio::test]
async fn sets_the_expiry_python_sets() {
    let Some(url) = redis_url() else { return };
    let collection = unique();
    let store = RedisStore::connect(&url)
        .await
        .unwrap()
        .with_clock(noon_clock());
    let mut connection = connection(&url).await;
    for (millis, want) in [(60_500, 60), (300, 1), (3_600_000, 3600)] {
        let ttl = Ttl::After(Duration::from_millis(millis));
        store.put(&collection, "k", Map::new(), ttl).await.unwrap();
        let got: i64 = connection.ttl(format!("{collection}::k")).await.unwrap();
        assert_eq!(got, want, "a TTL of {millis} ms");
    }
    store
        .put(&collection, "k", Map::new(), Ttl::Never)
        .await
        .unwrap();
    let got: i64 = connection.ttl(format!("{collection}::k")).await.unwrap();
    assert_eq!(got, -1, "a value that never expires has no Redis expiry");
}

#[tokio::test]
async fn a_value_that_is_not_an_entry_reads_as_missing() {
    let Some(url) = redis_url() else { return };
    let collection = unique();
    let mut connection = connection(&url).await;
    let _: () = connection
        .set(format!("{collection}::k"), "not json")
        .await
        .unwrap();
    let store = RedisStore::connect(&url).await.unwrap();
    assert_eq!(store.get(&collection, "k").await.unwrap(), None);
    assert!(!store.delete(&collection, "k").await.unwrap());
    let exists: bool = connection.exists(format!("{collection}::k")).await.unwrap();
    assert!(!exists);
}

/// A value that is not an entry document reads as missing, so
/// `put_if_absent` replaces it, including the empty string, which the
/// script also matches against a missing key.  The entry it writes
/// expires in Redis as a put's does.
#[tokio::test]
async fn put_if_absent_replaces_a_value_that_is_not_an_entry() {
    let Some(url) = redis_url() else { return };
    let mut connection = connection(&url).await;
    let store = RedisStore::connect(&url).await.unwrap();
    for junk in ["not json", ""] {
        let collection = unique();
        let redis_key = format!("{collection}::k");
        let _: () = connection.set(&redis_key, junk).await.unwrap();
        let ttl = Ttl::After(Duration::from_secs(60));
        assert!(
            !store
                .put_if_present(&collection, "k", Map::new(), ttl)
                .await
                .unwrap()
        );
        let stored = store.put_if_absent(&collection, "k", Map::new(), ttl).await;
        let seconds: i64 = connection.ttl(&redis_key).await.unwrap();
        assert_eq!(
            (stored.unwrap(), (1..=60).contains(&seconds)),
            (true, true),
            "over {junk:?}, with a TTL of {seconds}"
        );
    }
}

#[tokio::test]
async fn reports_errors_from_redis() {
    let Some(url) = redis_url() else { return };
    let collection = unique();
    let mut connection = connection(&url).await;
    let _: () = connection
        .hset(format!("{collection}::k"), "field", "value")
        .await
        .unwrap();
    let store = RedisStore::connect(&url).await.unwrap();
    let err = store.get(&collection, "k").await.unwrap_err();
    assert!(matches!(err, StoreError::Backend(_)), "{err}");
    assert!(err.to_string().contains("WRONGTYPE"), "{err}");
    assert!(store.delete(&collection, "k").await.is_err());
    let claim = store.put_if_absent(&collection, "k", Map::new(), Ttl::Never);
    assert!(claim.await.unwrap_err().to_string().contains("WRONGTYPE"));
    let err = store
        .put(&collection, "k", Map::new(), Ttl::After(Duration::ZERO))
        .await
        .unwrap_err();
    assert!(matches!(err, StoreError::InvalidTtl), "{err}");
}

#[tokio::test]
async fn reports_a_url_it_cannot_use() {
    let err = RedisStore::connect("http://localhost").await.unwrap_err();
    assert!(matches!(err, StoreError::Backend(_)), "{err}");
}
