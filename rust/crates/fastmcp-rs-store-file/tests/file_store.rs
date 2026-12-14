//! The file store, through the public API.  `tests/testdata/python-tree` is
//! a tree that Python's file store wrote; `interop/store_python.py` writes
//! it.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{
    collections::BTreeSet,
    path::{Path, PathBuf},
    time::{Duration, SystemTime, UNIX_EPOCH},
};

use fastmcp::store::{ManualClock, Store, StoreError, Ttl, testing::check_store};
use fastmcp_store_file::FileStore;
use serde_json::{Map, Value, json};

/// The time the golden entries were written at.
fn noon() -> SystemTime {
    UNIX_EPOCH + Duration::from_hours(499_140)
}

fn object(value: Value) -> Map<String, Value> {
    let Value::Object(object) = value else {
        unreachable!("the tests store objects")
    };
    object
}

fn golden_tree() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/testdata/python-tree")
}

/// The paths of the files in the collection directories under `dir`,
/// relative to it.
fn files(dir: &Path) -> BTreeSet<String> {
    let mut found = BTreeSet::new();
    let collections = std::fs::read_dir(dir).unwrap().map(|e| e.unwrap().path());
    for collection in collections.filter(|p| p.is_dir()) {
        for file in std::fs::read_dir(&collection).unwrap() {
            let path = file.unwrap().path();
            found.insert(
                path.strip_prefix(dir)
                    .unwrap()
                    .to_string_lossy()
                    .replace('\\', "/"),
            );
        }
    }
    found
}

/// A store in a new temporary directory, with a clock stopped at noon.
fn open() -> (FileStore, tempfile::TempDir, ManualClock) {
    let dir = tempfile::tempdir().unwrap();
    let clock = ManualClock::new(noon());
    let store = FileStore::new(dir.path())
        .unwrap()
        .with_clock(clock.clone());
    (store, dir, clock)
}

#[tokio::test(flavor = "multi_thread")]
async fn the_file_store_passes_the_store_checks() {
    let dir = tempfile::tempdir().unwrap();
    check_store(|clock| FileStore::new(dir.path()).unwrap().with_clock(clock)).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn an_update_racing_a_delete_cannot_restore_the_entry() {
    let (first, dir, clock) = open();
    let second = FileStore::new(dir.path()).unwrap().with_clock(clock);
    first.put("c", "k", Map::new(), Ttl::Never).await.unwrap();
    let (updated, deleted) = tokio::join!(
        first.put_if_present("c", "k", object(json!({"revision": 2})), Ttl::Never),
        second.delete("c", "k"),
    );
    updated.unwrap();
    assert!(deleted.unwrap());
    assert!(first.get("c", "k").await.unwrap().is_none());
}

#[tokio::test(flavor = "multi_thread")]
async fn two_file_store_instances_replace_one_expired_entry_once() {
    let (first, dir, clock) = open();
    let second = FileStore::new(dir.path())
        .unwrap()
        .with_clock(clock.clone());
    first
        .put(
            "consent",
            "jti",
            Map::new(),
            Ttl::After(Duration::from_secs(1)),
        )
        .await
        .unwrap();
    clock.advance(Duration::from_secs(2));
    let first_value = object(json!({"writer": "first"}));
    let second_value = object(json!({"writer": "second"}));

    let (first_stored, second_stored) = tokio::join!(
        first.put_if_absent("consent", "jti", first_value.clone(), Ttl::Never),
        second.put_if_absent("consent", "jti", second_value.clone(), Ttl::Never),
    );

    let first_stored = first_stored.unwrap();
    let second_stored = second_stored.unwrap();
    assert_ne!(first_stored, second_stored);
    let stored = first.get("consent", "jti").await.unwrap();
    assert_eq!(first_stored, stored == Some(first_value));
    assert_eq!(second_stored, stored == Some(second_value));
}

#[tokio::test]
async fn reads_a_tree_python_wrote() {
    let store = FileStore::new(golden_tree())
        .unwrap()
        .with_clock(ManualClock::new(noon()));
    let client = store
        .get(
            "mcp-oauth-proxy-clients",
            "https://claude.ai/oauth/claude-code-client-metadata",
        )
        .await
        .unwrap()
        .unwrap();
    assert_eq!(client["scope"], "read write");
    let token = store
        .get("mcp-upstream-tokens", "a1b2c3")
        .await
        .unwrap()
        .unwrap();
    assert_eq!(token["access_token"], "at-ключ");
    assert_eq!(token["nested"], json!({"list": [1, 2.5, null, true]}));
    let plain = store.get("plain_collection", "plain_key").await.unwrap();
    assert_eq!(plain, Some(object(json!({"n": 1}))));
    let expired = store
        .get("mcp-oauth-proxy-clients", "expired")
        .await
        .unwrap();
    assert_eq!(expired, None);
}

#[tokio::test]
async fn writes_the_files_python_writes() {
    let (store, dir, _) = open();
    let entries = [
        (
            "mcp-oauth-proxy-clients",
            "https://claude.ai/oauth/claude-code-client-metadata",
        ),
        ("mcp-upstream-tokens", "a1b2c3"),
        ("plain_collection", "plain_key"),
        ("mcp-oauth-proxy-clients", "expired"),
    ];
    for (collection, key) in entries {
        store
            .put(collection, key, Map::new(), Ttl::Never)
            .await
            .unwrap();
    }
    assert_eq!(files(dir.path()), files(&golden_tree()));
}

#[tokio::test]
async fn reports_a_file_that_is_not_an_entry() {
    let (store, dir, _) = open();
    std::fs::create_dir(dir.path().join("c")).unwrap();
    std::fs::write(dir.path().join("c/k.json"), "{}").unwrap();
    let err = store.get("c", "k").await.unwrap_err();
    assert_eq!(
        err.to_string(),
        r#"the value of "k" in collection "c" cannot be read: its value is missing or not a JSON object"#
    );
    let err = store.put_if_present("c", "k", Map::new(), Ttl::Never).await;
    assert!(matches!(err, Err(StoreError::Unreadable { .. })), "{err:?}");
    let err = store.put_if_absent("c", "k", Map::new(), Ttl::Never).await;
    assert!(matches!(err, Err(StoreError::Unreadable { .. })), "{err:?}");
    assert!(!store.delete("c", "k").await.unwrap());
    assert!(!dir.path().join("c/k.json").exists());
}

#[tokio::test]
async fn refuses_collection_names_python_reserves() {
    let (store, _dir, _) = open();
    for collection in ["", "S_x", "H_x"] {
        let err = store.get(collection, "k").await.unwrap_err();
        assert!(matches!(err, StoreError::InvalidCollection { .. }), "{err}");
    }
}

#[tokio::test]
async fn a_delete_puts_back_what_it_cannot_read() {
    let (store, dir, _) = open();
    std::fs::create_dir_all(dir.path().join("c/k.json")).unwrap();
    assert!(store.delete("c", "k").await.is_err());
    assert_eq!(files(dir.path()), BTreeSet::from(["c/k.json".to_owned()]));
}

#[tokio::test]
async fn a_failed_put_leaves_no_temporary_file() {
    let (store, dir, _) = open();
    std::fs::create_dir_all(dir.path().join("c/k.json/inside")).unwrap();
    assert!(store.put("c", "k", Map::new(), Ttl::Never).await.is_err());
    assert_eq!(files(dir.path()), BTreeSet::from(["c/k.json".to_owned()]));
}

#[tokio::test]
async fn a_failed_put_if_absent_leaves_no_temporary_file() {
    let (store, dir, _) = open();
    std::fs::create_dir_all(dir.path().join("c/k.json/inside")).unwrap();
    let result = store.put_if_absent("c", "k", Map::new(), Ttl::Never).await;
    assert!(result.is_err());
    assert_eq!(files(dir.path()), BTreeSet::from(["c/k.json".to_owned()]));
}

#[tokio::test]
async fn an_unusable_put_lock_fails_closed_and_leaves_no_entry() {
    let (store, dir, _) = open();
    std::fs::create_dir(dir.path().join(".fastmcp-put-if-absent.lock")).unwrap();

    let result = store
        .put_if_absent("c", "jti", Map::new(), Ttl::Never)
        .await;
    let ordinary = store.put("c", "ordinary", Map::new(), Ttl::Never).await;

    assert!(matches!(result, Err(StoreError::Io(_))), "{result:?}");
    assert!(matches!(ordinary, Err(StoreError::Io(_))), "{ordinary:?}");
    assert_eq!(store.get("c", "jti").await.unwrap(), None);
    assert_eq!(store.get("c", "ordinary").await.unwrap(), None);
    assert!(files(dir.path()).is_empty());
}

#[tokio::test]
async fn a_contended_put_if_absent_times_out_without_claiming_the_key() {
    let (store, dir, _) = open();
    let lock = std::fs::OpenOptions::new()
        .read(true)
        .write(true)
        .create(true)
        .truncate(false)
        .open(dir.path().join(".fastmcp-put-if-absent.lock"))
        .unwrap();
    lock.try_lock().unwrap();

    let result = store
        .put_if_absent("jtis", "used", Map::new(), Ttl::Never)
        .await;

    assert!(
        matches!(result, Err(StoreError::Io(error)) if error.kind() == std::io::ErrorKind::TimedOut)
    );
    assert_eq!(store.get("jtis", "used").await.unwrap(), None);
    assert!(files(dir.path()).is_empty());
}

#[tokio::test]
async fn cull_keeps_an_expired_entry_when_the_mutation_lock_is_unusable() {
    let (store, dir, clock) = open();
    store
        .put(
            "c",
            "expired",
            Map::new(),
            Ttl::After(Duration::from_secs(1)),
        )
        .await
        .unwrap();
    clock.advance(Duration::from_secs(2));
    std::fs::remove_file(dir.path().join(".fastmcp-put-if-absent.lock")).unwrap();
    std::fs::create_dir(dir.path().join(".fastmcp-put-if-absent.lock")).unwrap();

    store.cull().await.unwrap();

    assert!(files(dir.path()).contains("c/expired.json"));
}

#[tokio::test]
async fn a_put_checks_the_ttl_before_it_writes() {
    let (store, dir, _) = open();
    let err = store
        .put("c", "k", Map::new(), Ttl::After(Duration::ZERO))
        .await
        .unwrap_err();
    assert!(matches!(err, StoreError::InvalidTtl));
    assert!(!dir.path().join("c").exists());
}

#[tokio::test]
async fn cull_removes_expired_entries_only() {
    let (store, dir, clock) = open();
    let hour = Ttl::After(Duration::from_secs(3600));
    store.put("a", "expired", Map::new(), hour).await.unwrap();
    store
        .put("a", "live", Map::new(), Ttl::Never)
        .await
        .unwrap();
    store.put("b", "expired", Map::new(), hour).await.unwrap();
    std::fs::write(dir.path().join("a/garbage.json"), "not json").unwrap();
    std::fs::write(dir.path().join("a/tmp1.tmp"), "{}").unwrap();
    std::fs::write(dir.path().join("a-info.json"), "{}").unwrap();
    clock.advance(Duration::from_secs(3600));

    store.cull().await.unwrap();

    let want = ["a/garbage.json", "a/live.json", "a/tmp1.tmp"].map(str::to_owned);
    assert_eq!(files(dir.path()), BTreeSet::from(want));
    assert!(dir.path().join("a-info.json").exists());
}

/// An operation runs to the end on tokio's blocking pool even when its
/// caller stops waiting, so a cancelled put or delete does its whole work
/// and leaves no temporary file behind.  With one blocking thread, the pool
/// runs work in the order it was queued, so the last get returns only after
/// the cancelled calls have finished.
#[test]
fn a_cancelled_call_finishes_its_work() {
    let runtime = tokio::runtime::Builder::new_current_thread()
        .max_blocking_threads(1)
        .build()
        .unwrap();
    let (store, dir, _) = open();
    runtime.block_on(async {
        store.put("c", "k", Map::new(), Ttl::Never).await.unwrap();
        let put = Box::pin(store.put("c", "j", Map::new(), Ttl::Never));
        let delete = Box::pin(store.delete("c", "k"));
        // Polling each once queues its work, which may finish before the
        // poll returns; dropping it then cancels the wait.
        let _ = futures::poll!(put);
        let _ = futures::poll!(delete);
        store.get("c", "j").await.unwrap();
    });
    assert_eq!(files(dir.path()), BTreeSet::from(["c/j.json".to_owned()]));
}

#[cfg(unix)]
mod unix {
    use std::{
        io::ErrorKind,
        os::unix::fs::{PermissionsExt, symlink},
        time::Duration,
    };

    use std::collections::BTreeSet;

    use fastmcp::store::{Entry, Store, StoreError, Ttl};
    use fastmcp_store_file::FileStore;
    use serde_json::Map;

    use super::{files, noon, open};

    /// The store holds its root open, so a directory that later takes the
    /// root's path, here through a rename, cannot redirect it: every operation
    /// opens its collection relative to the directory the store opened.  On
    /// Windows the open root cannot be renamed at all.
    #[tokio::test]
    async fn keeps_using_the_directory_it_opened() {
        let parent = tempfile::tempdir().unwrap();
        let (root, moved) = (parent.path().join("root"), parent.path().join("moved"));
        let store = FileStore::new(&root).unwrap();
        store.put("c", "k", Map::new(), Ttl::Never).await.unwrap();
        std::fs::rename(&root, &moved).unwrap();
        std::fs::create_dir(&root).unwrap();

        store.put("c", "j", Map::new(), Ttl::Never).await.unwrap();
        assert!(store.delete("c", "k").await.unwrap());

        assert_eq!(files(&moved), BTreeSet::from(["c/j.json".to_owned()]));
        assert_eq!(files(&root), BTreeSet::new());
    }

    #[tokio::test]
    async fn keeps_its_files_private() {
        let (store, dir, _) = open();
        store.put("c", "k", Map::new(), Ttl::Never).await.unwrap();
        let mode = |p: &str| {
            std::fs::metadata(dir.path().join(p))
                .unwrap()
                .permissions()
                .mode()
                & 0o777
        };
        assert_eq!((mode("c"), mode("c/k.json")), (0o700, 0o600));
    }

    /// A directory outside the root, holding a file under the name the
    /// store gives key `k`, with an entry that expired an hour before the
    /// store's clock.
    fn outside() -> tempfile::TempDir {
        let outside = tempfile::tempdir().unwrap();
        let start = noon() - Duration::from_secs(7200);
        let entry = Entry::new(Map::new(), Ttl::After(Duration::from_secs(3600)), start).unwrap();
        std::fs::write(outside.path().join("k.json"), entry.to_document()).unwrap();
        outside
    }

    fn refused(error: StoreError) -> bool {
        matches!(error, StoreError::Io(e) if e.kind() == ErrorKind::PermissionDenied)
    }

    /// A link from a collection's directory out of the root is what a
    /// process racing the store would swap in between a check and a use;
    /// the store resolves each path relative to its open root, so it
    /// refuses the link whenever it appears.
    #[tokio::test]
    async fn refuses_a_link_out_of_the_root() {
        let (store, dir, _) = open();
        let outside = outside();
        symlink(outside.path(), dir.path().join("c")).unwrap();

        assert!(refused(store.get("c", "k").await.unwrap_err()));
        let err = store.put("c", "k", Map::new(), Ttl::Never).await;
        assert!(refused(err.unwrap_err()));
        let err = store.put_if_absent("c", "k", Map::new(), Ttl::Never).await;
        assert!(refused(err.unwrap_err()));
        assert!(refused(store.delete("c", "k").await.unwrap_err()));
        store.cull().await.unwrap();

        let left = std::fs::read_dir(outside.path()).unwrap().count();
        assert_eq!(left, 1, "the file outside the root is untouched");
    }

    /// The same, for a link from a key's file out of its collection.
    #[tokio::test]
    async fn refuses_a_file_link_out_of_the_root() {
        let (store, dir, _) = open();
        let outside = outside();
        store.put("c", "j", Map::new(), Ttl::Never).await.unwrap();
        symlink(outside.path().join("k.json"), dir.path().join("c/k.json")).unwrap();

        assert!(refused(store.get("c", "k").await.unwrap_err()));
        store.cull().await.unwrap();

        assert!(outside.path().join("k.json").exists());
    }

    #[tokio::test]
    async fn reports_a_path_it_cannot_resolve() {
        let (store, dir, _) = open();
        std::fs::write(
            dir.path().join("c"),
            "a file where the collection's directory goes",
        )
        .unwrap();
        let err = store.get("c", "k").await.unwrap_err();
        assert!(matches!(err, StoreError::Io(_)), "{err}");
    }

    #[test]
    fn reports_a_directory_it_cannot_create() {
        let dir = tempfile::tempdir().unwrap();
        std::fs::write(dir.path().join("file"), "").unwrap();
        assert!(FileStore::new(dir.path().join("file/store")).is_err());
    }
}

#[cfg(windows)]
mod windows {
    use std::process::Command;

    use fastmcp::store::{Store, Ttl};
    use serde_json::Map;

    use super::open;

    /// A junction needs no privilege on Windows, so it is the link another
    /// process would plant.  The store refuses it as it refuses a symbolic
    /// link on Unix, and the directory it leads to is untouched.
    #[tokio::test]
    async fn refuses_a_junction_out_of_the_root() {
        let (store, dir, _) = open();
        let outside = tempfile::tempdir().unwrap();
        std::fs::write(outside.path().join("k.json"), "not an entry").unwrap();
        let status = Command::new("cmd")
            .args(["/C", "mklink", "/J"])
            .arg(dir.path().join("c"))
            .arg(outside.path())
            .status()
            .unwrap();
        assert!(status.success());

        assert!(store.get("c", "k").await.is_err());
        assert!(store.put("c", "j", Map::new(), Ttl::Never).await.is_err());
        assert!(store.delete("c", "k").await.is_err());
        store.cull().await.unwrap();

        let left = std::fs::read_dir(outside.path()).unwrap().count();
        assert_eq!(left, 1, "the directory outside the root is untouched");
        let text = std::fs::read_to_string(outside.path().join("k.json")).unwrap();
        assert_eq!(text, "not an entry");
    }
}
