//! Limits and failures in the Redis task records.

use std::time::Duration;

use docket::Docket;
use redis::AsyncCommands;
use rstest::{fixture, rstest};

use super::{Refused, Store};

#[fixture]
async fn store() -> Store {
    Store {
        docket: Docket::builder(crate::ids::task_id(), "memory://")
            .connect()
            .await
            .unwrap(),
        ttl: Duration::from_mins(15),
        max_tasks: 10,
        max_per_caller: 1,
    }
}

#[rstest]
#[tokio::test]
async fn a_live_record_still_counts_after_the_callers_index_expires(#[future(awt)] store: Store) {
    let caller = "auth:user";
    let first = store.record_key(caller, "one");
    let second = store.record_key(caller, "two");
    let fields = [("state", "running".to_owned())];
    store.create(caller, &first, &fields).await.unwrap();
    let mut redis = store.redis().await.unwrap();
    // Polling can keep a record alive beyond the original expiry of
    // its caller's index. Expire just that index without a clock race.
    let _: usize = redis
        .del(format!("{}s:{caller}", store.prefix()))
        .await
        .unwrap();

    let result = store.create(caller, &second, &fields).await.unwrap();

    assert_eq!(result, Some(Refused::Caller(1)));
}

#[rstest]
#[tokio::test]
async fn an_unreadable_record_fails_closed(#[future(awt)] store: Store) {
    let key = store.record_key("anon", "broken");
    store
        .create("anon", &key, &[("state", "unknown".to_owned())])
        .await
        .unwrap();

    let error = store.read(&key).await.unwrap_err();

    assert!(
        error
            .to_string()
            .contains("The background task store failed")
    );
}

#[rstest]
#[tokio::test]
async fn an_expired_record_releases_both_limits(#[future(awt)] mut store: Store) {
    store.max_tasks = 1;
    let first = store.record_key("anon", "one");
    let second = store.record_key("anon", "two");
    // A process can disappear after reserving a slot but before enqueue.
    let fields = [
        ("state", "running".to_owned()),
        ("base", "anon:one:tool:report".to_owned()),
        ("updated", "1".to_owned()),
    ];
    store.create("anon", &first, &fields).await.unwrap();
    let mut redis = store.redis().await.unwrap();
    let _: bool = redis.pexpire(first, 0).await.unwrap();

    let result = store.create("anon", &second, &fields).await.unwrap();

    assert_eq!(result, None);
}

#[rstest]
#[tokio::test]
async fn a_client_and_its_subject_have_separate_limits(#[future(awt)] store: Store) {
    let first = store.record_key("auth:app|alice", "one");
    let second = store.record_key("auth:app", "two");
    let fields = [("state", "running".to_owned())];
    store
        .create("auth:app|alice", &first, &fields)
        .await
        .unwrap();

    let result = store.create("auth:app", &second, &fields).await.unwrap();

    assert_eq!(result, None);
}

#[rstest]
#[tokio::test]
async fn repeated_version_conflicts_end_with_a_retryable_error(#[future(awt)] store: Store) {
    let key = store.record_key("anon", "conflict");
    // A missing version can never match the version the writer read.
    let fields = [
        ("state", "running".to_owned()),
        ("poll", "1000".to_owned()),
        ("leg", "1".to_owned()),
        ("created", "1".to_owned()),
        ("updated", "1".to_owned()),
        (
            "snapshot",
            r#"{"requestId":1,"method":"tools/call","meta":{}}"#.to_owned(),
        ),
    ];
    store.create("anon", &key, &fields).await.unwrap();

    let error = store
        .change(&key, |_| Some(vec![("cancelled", "1".to_owned())]))
        .await
        .unwrap_err();

    assert!(error.to_string().contains("kept changing"), "{error}");
}

#[rstest]
#[case::private(None, false, docket::State::Cancelled)]
#[case::shared(Some(crate::ids::task_id()), true, docket::State::Scheduled)]
#[tokio::test]
async fn shutdown_only_removes_private_records_and_reservations(
    #[case] name: Option<String>,
    #[case] retained: bool,
    #[case] expected: docket::State,
) {
    use crate::TasksExtension;
    use fastmcp::{FastMCP, extension::ServerExtension};
    let extension = TasksExtension::new().url("memory://");
    let extension = match name {
        Some(name) => extension.name(name),
        None => extension,
    };
    extension
        .start(FastMCP::new("server").handle())
        .await
        .unwrap();
    let live = extension.live().unwrap();
    let store = &live.store;
    let key = store.record_key("anon", "one");
    store
        .create("anon", &key, &[("state", "parked".to_owned())])
        .await
        .unwrap();
    let leg: crate::leg::Leg =
        serde_json::from_value(serde_json::json!({"record":key,"leg":1})).unwrap();
    let queued = store
        .docket
        .add(leg)
        .after(Duration::from_mins(1))
        .await
        .unwrap();
    let mut redis = store.redis().await.unwrap();

    extension.stop().await;

    let record: bool = redis.exists(&key).await.unwrap();
    let reservation: bool = redis.hexists(store.slots(), &key).await.unwrap();
    assert_eq!((record, reservation), (retained, retained));
    assert_eq!(queued.status().await.unwrap().unwrap().state, expected);
}
