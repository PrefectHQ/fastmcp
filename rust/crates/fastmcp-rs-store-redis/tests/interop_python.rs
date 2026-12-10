//! Python `FastMCP` reads what this store writes to Redis, plain and
//! encrypted, and sets the same Redis expiry.  The Python side is
//! `interop/store_python.py`, run with `uv run --script`, which installs
//! the versions pinned in the script.  Every test here is ignored because
//! it needs uv, network access, and Redis; `just interop` runs them.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod support;

use std::{collections::BTreeMap, process::Stdio, time::Duration};

use fastmcp::store::{Store, Ttl};
use fastmcp_store_encrypted::{EncryptedStore, key_from_secret};
use fastmcp_store_redis::RedisStore;
use redis::AsyncCommands;
use serde_json::{Value, json};
use support::{connection, redis_url, unique};
use tokio::process::Command;

const SCRIPT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../../interop/store_python.py");

/// Runs the script's `command` with `spec` in a file, and decodes the JSON
/// it prints.  A run bounds the first uv call, which downloads Python's
/// `fastmcp`.
async fn python(command: &str, spec: &Value) -> Value {
    let dir = tempfile::tempdir().unwrap();
    let spec_file = dir.path().join("spec.json");
    std::fs::write(&spec_file, spec.to_string()).unwrap();
    let mut uv = Command::new("uv");
    uv.args(["run", "--quiet", "--script", SCRIPT, command])
        .arg(&spec_file)
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    let output = tokio::time::timeout(Duration::from_secs(300), uv.output())
        .await
        .unwrap()
        .unwrap();
    assert!(
        output.status.success(),
        "the Python script exited with {}",
        output.status
    );
    serde_json::from_slice(&output.stdout).unwrap()
}

/// The entries these tests write for Python to read: collection, key, and
/// value, and whether it has a TTL.
fn entries(prefix: &str) -> Vec<(String, &'static str, Value, bool)> {
    vec![
        (
            format!("{prefix}mcp-oauth-proxy-clients"),
            "https://claude.ai/oauth/claude-code-client-metadata",
            json!({"client_id": "x", "redirect_uris": ["http://127.0.0.1:1/cb"]}),
            false,
        ),
        (
            format!("{prefix}mcp-upstream-tokens"),
            "a1b2c3",
            json!({"access_token": "at-ключ", "n": [1, 2.5, null, true], "html": "<&>"}),
            true,
        ),
    ]
}

/// Writes the entries through `store`, has Python read them from Redis,
/// through Fernet with `fernet_key` when there is one, and checks what it
/// read.
async fn python_reads(url: &str, store: &impl Store, fernet_key: Option<&str>) {
    let entries = entries(&unique());
    for (collection, key, value, expires) in &entries {
        let Value::Object(value) = value.clone() else {
            unreachable!()
        };
        let ttl = if *expires {
            Ttl::After(Duration::from_secs(3600))
        } else {
            Ttl::Never
        };
        store.put(collection, key, value, ttl).await.unwrap();
    }
    let spec = json!({
        "tree": null,
        "redis_url": url,
        "fernet_key": fernet_key,
        "entries": entries.iter().map(|(c, k, _, _)| json!([c, k])).collect::<Vec<_>>(),
    });
    let want: Vec<Value> = entries.into_iter().map(|(_, _, value, _)| value).collect();
    assert_eq!(python("read", &spec).await, Value::from(want));
}

#[tokio::test]
#[ignore = "needs uv, network access, and Redis; run with `just interop`"]
async fn python_reads_what_rust_wrote() {
    let Some(url) = redis_url() else { return };
    let store = RedisStore::connect(&url).await.unwrap();
    python_reads(&url, &store, None).await;
}

#[tokio::test]
#[ignore = "needs uv, network access, and Redis; run with `just interop`"]
async fn python_reads_what_rust_encrypted() {
    let Some(url) = redis_url() else { return };
    let key = key_from_secret("rust-client-secret", "fastmcp-storage-encryption-key");
    let store = EncryptedStore::new(RedisStore::connect(&url).await.unwrap(), &key).unwrap();
    python_reads(&url, &store, Some(&key)).await;
}

/// Python measures the time left after it builds an entry, so a TTL of a
/// whole number of seconds is set one second short.  Both sides run with
/// the system clock here.
#[tokio::test]
#[ignore = "needs uv, network access, and Redis; run with `just interop`"]
async fn sets_the_expiry_python_sets() {
    let Some(url) = redis_url() else { return };
    let ttls = BTreeMap::from([
        ("k60", 60.0),
        ("k3600", 3600.0),
        ("k1.5", 1.5),
        ("k0.5", 0.5),
    ]);
    let python_collection = unique();
    let spec = json!({"redis_url": url, "collection": python_collection, "ttls": ttls});
    let python_ttls = python("ex", &spec).await;

    let collection = unique();
    let store = RedisStore::connect(&url).await.unwrap();
    let mut connection = connection(&url).await;
    let mut rust_ttls = BTreeMap::new();
    for (key, seconds) in ttls {
        let ttl = Ttl::After(Duration::from_secs_f64(seconds));
        store
            .put(&collection, key, serde_json::Map::new(), ttl)
            .await
            .unwrap();
        let got: i64 = connection
            .ttl(format!("{collection}::{key}"))
            .await
            .unwrap();
        rust_ttls.insert(key, got);
    }
    assert_eq!(json!(rust_ttls), python_ttls);
}
