//! The encrypted store, through the public API.  `tests/testdata` holds what
//! Python wrote through `FernetEncryptionWrapper` over its file store, and
//! the keys Python `FastMCP` derives; `interop/store_python.py` writes them.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{
    path::Path,
    time::{Duration, UNIX_EPOCH},
};

use base64::{
    Engine,
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
};
use fastmcp::store::{
    AnyStore, ManualClock, MemoryStore, Store, StoreError, Ttl, testing::check_store,
};
use fastmcp_store_encrypted::{EncryptedStore, key_from_passphrase, key_from_secret};
use fastmcp_store_file::FileStore;
use hmac::{KeyInit, Mac};
use serde_json::{Map, Value, json};
use sha2::{Digest, Sha256};

// The inputs `interop/store_python.py` derives its keys from.
const PYTHON_CLIENT_SECRET: &str = "upstream-client-secret-value";
const PYTHON_PASSPHRASE: &str = "my-signing-passphrase";

/// `tests/testdata/python-keys.json`.
fn keys() -> Value {
    serde_json::from_str(include_str!("testdata/python-keys.json")).unwrap()
}

fn key(name: &str) -> String {
    keys()[name].as_str().unwrap().to_owned()
}

fn object(value: Value) -> Map<String, Value> {
    let Value::Object(object) = value else {
        unreachable!("the tests store objects")
    };
    object
}

/// Python's tree, read through a file store with a clock at the time
/// Python wrote it.
fn python_tree() -> FileStore {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/testdata/python-tree");
    let noon = UNIX_EPOCH + Duration::from_hours(499_140);
    FileStore::new(dir)
        .unwrap()
        .with_clock(ManualClock::new(noon))
}

#[tokio::test(flavor = "multi_thread")]
async fn the_encrypted_store_passes_the_store_checks() {
    let storage_key = key("storage_key");
    check_store(|clock| {
        EncryptedStore::new(MemoryStore::new().with_clock(clock), &storage_key).unwrap()
    })
    .await;
}

#[test]
fn derives_the_keys_python_derives() {
    let keys = keys();
    let signing_key = key_from_secret(PYTHON_CLIENT_SECRET, "fastmcp-jwt-signing-key");
    assert_eq!(signing_key, keys["signing_key_from_secret"]);
    let from_passphrase = key_from_passphrase(PYTHON_PASSPHRASE, "fastmcp-jwt-signing-key");
    assert_eq!(from_passphrase, keys["signing_key_from_passphrase"]);
    let storage_key = key_from_secret(&signing_key, "fastmcp-storage-encryption-key");
    assert_eq!(storage_key, keys["storage_key"]);
    // Python names its default store directory after the storage key.
    let digest = Sha256::digest(storage_key.as_bytes());
    assert_eq!(
        digest[..6]
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect::<Vec<_>>()
            .concat(),
        keys["storage_directory"]
    );
}

/// Python `FastMCP` signs the tokens it issues with HS256, keyed with the
/// signing key's base64url text, not the bytes it encodes.
#[test]
fn the_signing_key_text_verifies_pythons_tokens() {
    let token = key("hs256_token");
    let (signed, signature) = token.rsplit_once('.').unwrap();
    let mut mac =
        hmac::Hmac::<Sha256>::new_from_slice(key("signing_key_from_secret").as_bytes()).unwrap();
    mac.update(signed.as_bytes());
    assert_eq!(
        URL_SAFE_NO_PAD.encode(mac.finalize().into_bytes()),
        signature
    );
}

#[tokio::test]
async fn reads_what_python_encrypted() {
    let store = EncryptedStore::new(python_tree(), &key("storage_key")).unwrap();
    let client = store
        .get(
            "mcp-oauth-proxy-clients",
            "https://claude.ai/oauth/claude-code-client-metadata",
        )
        .await
        .unwrap()
        .unwrap();
    assert_eq!(
        client["redirect_uris"],
        json!(["http://127.0.0.1:33418/callback"])
    );
    let token = store
        .get("mcp-upstream-tokens", "a1b2c3")
        .await
        .unwrap()
        .unwrap();
    assert_eq!(token["access_token"], "at-ключ");
    let plain = store.get("plain_collection", "plain_key").await.unwrap();
    assert_eq!(plain, Some(object(json!({"n": 1}))));
    assert_eq!(
        store
            .get("mcp-oauth-proxy-clients", "expired")
            .await
            .unwrap(),
        None
    );
    let unencrypted = store
        .get("mcp-upstream-tokens", "unencrypted")
        .await
        .unwrap();
    assert_eq!(unencrypted, Some(object(json!({"plain": true}))));
}

#[tokio::test]
async fn a_previous_key_reads_what_it_encrypted() {
    let storage_key = key("storage_key");
    let current = EncryptedStore::new(python_tree(), &storage_key).unwrap();
    let err = current
        .get("mcp-upstream-tokens", "old-key")
        .await
        .unwrap_err();
    assert_eq!(
        err.to_string(),
        r#"the value of "old-key" in collection "mcp-upstream-tokens" cannot be decrypted: no key verifies the token"#
    );
    let missing = current.unreadable_as_missing();
    assert_eq!(
        missing.get("mcp-upstream-tokens", "old-key").await.unwrap(),
        None
    );
    let rotated = EncryptedStore::new(python_tree(), &storage_key)
        .unwrap()
        .with_previous_key(&key("old_key"))
        .unwrap();
    let value = rotated.get("mcp-upstream-tokens", "old-key").await.unwrap();
    assert_eq!(value, Some(object(json!({"rotated": true}))));
}

#[tokio::test]
async fn writes_pythons_envelope() {
    let inner = AnyStore::new(MemoryStore::new());
    let store = EncryptedStore::new(inner.clone(), &key("storage_key")).unwrap();
    store
        .put("c", "k", object(json!({"a": 1})), Ttl::Never)
        .await
        .unwrap();
    let envelope = inner.get("c", "k").await.unwrap().unwrap();
    assert_eq!(envelope.len(), 2);
    assert_eq!(envelope["__encryption_version__"], 1);
    let token = STANDARD
        .decode(envelope["__encrypted_data__"].as_str().unwrap())
        .unwrap();
    assert!(
        token.starts_with(b"gAAAAA"),
        "{}",
        String::from_utf8_lossy(&token)
    );
    assert!(store.delete("c", "k").await.unwrap());
}

/// Envelopes a get cannot open, and the reason it gives.
fn bad_envelopes() -> Vec<(Value, &'static str)> {
    let not_json = STANDARD.encode(
        fernet::Fernet::new(&key("storage_key"))
            .unwrap()
            .encrypt(b"[1]"),
    );
    vec![
        (
            json!({"__encrypted_data__": "x"}),
            "the envelope is malformed",
        ),
        (
            json!({"__encrypted_data__": 1, "__encryption_version__": 1}),
            "the envelope is malformed",
        ),
        (
            json!({"__encrypted_data__": "x", "__encryption_version__": 1.0}),
            "the envelope is malformed",
        ),
        (
            json!({"__encrypted_data__": "x", "__encryption_version__": 2}),
            "envelope version 2 is newer than 1",
        ),
        (
            json!({"__encrypted_data__": "!!", "__encryption_version__": 1}),
            "Invalid symbol 33, offset 0.",
        ),
        (
            json!({"__encrypted_data__": "Z0FBQQ==", "__encryption_version__": 1}),
            "no key verifies the token",
        ),
        (
            json!({"__encrypted_data__": not_json, "__encryption_version__": 1}),
            "the decrypted value is not a JSON object",
        ),
    ]
}

#[tokio::test]
async fn reports_an_envelope_it_cannot_open() {
    let inner = AnyStore::new(MemoryStore::new());
    let store = EncryptedStore::new(inner.clone(), &key("storage_key")).unwrap();
    for (envelope, reason) in bad_envelopes() {
        inner
            .put("c", "k", object(envelope.clone()), Ttl::Never)
            .await
            .unwrap();
        match store.get("c", "k").await {
            Err(StoreError::Decrypt { reason: got, .. }) => assert_eq!(got, reason, "{envelope}"),
            other => panic!("{envelope} read as {other:?}"),
        }
    }
    assert_eq!(store.get("c", "missing").await.unwrap(), None);
}

/// A token made with a clock ahead of this one decrypts, as it does in
/// Python, which checks no timestamp when it decrypts without a TTL.
#[tokio::test]
async fn reads_a_token_from_the_future() {
    let storage_key = key("storage_key");
    let future = fernet::Fernet::new(&storage_key)
        .unwrap()
        .encrypt_at_time(b"{\"a\":1}", u64::from(u32::MAX) * 4);
    let inner = AnyStore::new(MemoryStore::new());
    let envelope =
        json!({"__encrypted_data__": STANDARD.encode(future), "__encryption_version__": 1});
    inner
        .put("c", "k", object(envelope), Ttl::Never)
        .await
        .unwrap();
    let store = EncryptedStore::new(inner, &storage_key).unwrap();
    assert_eq!(
        store.get("c", "k").await.unwrap(),
        Some(object(json!({"a": 1})))
    );
}

#[test]
fn refuses_a_key_python_refuses() {
    let storage_key = key("storage_key");
    let unpadded = storage_key.trim_end_matches('=');
    let short = URL_SAFE_NO_PAD.encode([0; 16]) + "==";
    for bad in [unpadded, &short, "not a key"] {
        assert!(
            EncryptedStore::new(MemoryStore::new(), bad).is_err(),
            "{bad}"
        );
    }
    let store = EncryptedStore::new(MemoryStore::new(), &storage_key).unwrap();
    let err = store.with_previous_key("not a key").unwrap_err();
    assert_eq!(
        err.to_string(),
        "the key is not a Fernet key: 32 bytes in URL-safe base64 with padding"
    );
}

#[test]
fn debug_hides_the_keys() {
    let store = EncryptedStore::new(MemoryStore::new(), &key("storage_key")).unwrap();
    assert_eq!(
        format!("{store:?}"),
        "EncryptedStore { keys: 1, unreadable_as_missing: false, .. }"
    );
}
