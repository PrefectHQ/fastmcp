//! Python `FastMCP` and these stores read each other's file trees, plain and
//! encrypted.  The Python side is `interop/store_python.py`, run with `uv
//! run --script`, which installs the versions pinned in the script.  Every
//! test here is ignored because it needs uv and network access; `just
//! interop` runs them.  The Redis direction is in the Redis store's tests.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{
    collections::BTreeMap,
    path::{Path, PathBuf},
    process::Stdio,
    time::{Duration, SystemTime},
};

use fastmcp::store::{ManualClock, Store, Ttl};
use fastmcp_store_encrypted::{EncryptedStore, key_from_secret};
use fastmcp_store_file::FileStore;
use serde_json::{Value, json};
use tokio::process::Command;

const SCRIPT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../../interop/store_python.py");

/// The directories, under the repository root, that hold the files the
/// script's `golden` command writes.
const GOLDEN_DIRS: [&str; 4] = [
    "crates/fastmcp-sdk/tests/testdata",
    "crates/fastmcp-sdk-store-file/tests/testdata",
    "crates/fastmcp-sdk-store-encrypted/tests/testdata",
    "crates/fastmcp-sdk-store-redis/tests/testdata",
];

fn repository() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../..")
}

/// Runs the script with `args`, and returns what it prints.  A run bounds
/// the first uv call, which downloads Python's `fastmcp`.
async fn python(args: &[&str]) -> Vec<u8> {
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT])
        .args(args)
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    let output = tokio::time::timeout(Duration::from_secs(300), command.output())
        .await
        .unwrap()
        .unwrap();
    assert!(
        output.status.success(),
        "the Python script exited with {}",
        output.status
    );
    output.stdout
}

/// The contents of every file under `dir`, by path.
fn read_tree(dir: &Path) -> BTreeMap<PathBuf, Vec<u8>> {
    let mut files = BTreeMap::new();
    let mut pending = vec![dir.to_owned()];
    while let Some(next) = pending.pop() {
        for entry in std::fs::read_dir(next).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() {
                pending.push(path);
            } else {
                files.insert(
                    path.strip_prefix(dir).unwrap().to_owned(),
                    std::fs::read(&path).unwrap(),
                );
            }
        }
    }
    files
}

/// Regenerates the golden files with Python and fails when they differ
/// from the committed ones, so a change on either side shows up here.
#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_golden_files_are_current() {
    let out = tempfile::tempdir().unwrap();
    python(&["golden", out.path().to_str().unwrap()]).await;
    for dir in GOLDEN_DIRS {
        assert!(
            read_tree(&out.path().join(dir)) == read_tree(&repository().join(dir)),
            "{dir} differs from what the script writes now; run `uv run --script interop/store_python.py golden .` from the repository root"
        );
    }
}

/// The entries these tests write for Python to read: collection, key,
/// value, and whether it has expired.
fn entries() -> Vec<(&'static str, String, Value, bool)> {
    vec![
        (
            "mcp-oauth-proxy-clients",
            "https://claude.ai/oauth/claude-code-client-metadata".into(),
            json!({"client_id": "x", "redirect_uris": ["http://127.0.0.1:1/cb"]}),
            false,
        ),
        (
            "mcp-upstream-tokens",
            "a1b2c3".into(),
            json!({"access_token": "at-ключ", "n": [1, 2.5, null, true], "html": "<&>"}),
            false,
        ),
        (
            "plain_collection",
            "plain_key".into(),
            json!({"n": 1}),
            false,
        ),
        (
            "mcp-upstream-tokens",
            "x".repeat(300),
            json!({"long": true}),
            false,
        ),
        (
            "mcp-upstream-tokens",
            "expired".into(),
            json!({"gone": true}),
            true,
        ),
    ]
}

/// Has Python read [`entries`] from the tree at `dir`, through Fernet with
/// `fernet_key` when there is one, and checks what it read.
async fn python_reads_tree(dir: &Path, fernet_key: Option<&str>) {
    let mut spec = json!({"tree": dir, "fernet_key": fernet_key, "redis_url": null});
    spec["entries"] = entries().iter().map(|(c, k, _, _)| json!([c, k])).collect();
    let spec_file = dir.with_extension("spec.json");
    std::fs::write(&spec_file, spec.to_string()).unwrap();
    let read: Vec<Value> =
        serde_json::from_slice(&python(&["read", spec_file.to_str().unwrap()]).await).unwrap();
    let want: Vec<Value> = entries()
        .into_iter()
        .map(|(_, _, value, expired)| if expired { Value::Null } else { value })
        .collect();
    assert_eq!(read, want);
}

/// Writes `entries` through `store`, and the expired one through `past`,
/// whose clock is an hour behind.
async fn write_entries(store: &impl Store, past: &impl Store) {
    for (collection, key, value, expired) in entries() {
        let Value::Object(value) = value else {
            unreachable!()
        };
        if expired {
            past.put(collection, &key, value, Ttl::After(Duration::from_secs(60)))
                .await
                .unwrap();
        } else {
            store
                .put(collection, &key, value, Ttl::Never)
                .await
                .unwrap();
        }
    }
}

fn an_hour_ago() -> ManualClock {
    ManualClock::new(SystemTime::now() - Duration::from_secs(3600))
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn python_reads_a_tree_rust_wrote() {
    let dir = tempfile::tempdir().unwrap();
    let tree = dir.path().join("tree");
    let store = FileStore::new(&tree).unwrap();
    let past = FileStore::new(&tree).unwrap().with_clock(an_hour_ago());
    write_entries(&store, &past).await;
    python_reads_tree(&tree, None).await;
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn python_reads_an_encrypted_tree_rust_wrote() {
    let dir = tempfile::tempdir().unwrap();
    let tree = dir.path().join("tree");
    let signing_key = key_from_secret("rust-client-secret", "fastmcp-jwt-signing-key");
    let key = key_from_secret(&signing_key, "fastmcp-storage-encryption-key");
    let store = EncryptedStore::new(FileStore::new(&tree).unwrap(), &key).unwrap();
    let past = EncryptedStore::new(
        FileStore::new(&tree).unwrap().with_clock(an_hour_ago()),
        &key,
    )
    .unwrap();
    write_entries(&store, &past).await;
    python_reads_tree(&tree, Some(&key)).await;
}
