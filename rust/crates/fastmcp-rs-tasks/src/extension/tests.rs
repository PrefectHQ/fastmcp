use std::time::Duration;

use crate::{leg, store::Outcome};
use fastmcp::{FastMCP, extension::ServerExtension};
use redis::AsyncCommands;

use rstest::rstest;

use super::TasksExtension;

#[rstest]
#[case(" 3 ", "1.25", 3, 1250)]
#[case("invalid", "0", 10, 900_000)]
#[case("0.5", "inf", 10, 900_000)]
#[case("1.5", "0.0001", 10, 900_000)]
fn invalid_settings_use_the_defaults(
    #[case] workers: &str,
    #[case] ttl: &str,
    #[case] concurrency: usize,
    #[case] millis: u64,
) {
    let extension = TasksExtension::from_env(|name| match name {
        "FASTMCP_DOCKET_CONCURRENCY" => Some(workers.to_owned()),
        "FASTMCP_DOCKET_EXECUTION_TTL" => Some(ttl.to_owned()),
        _ => None,
    });

    assert_eq!(
        (extension.concurrency, extension.ttl),
        (concurrency, Duration::from_millis(millis))
    );
}

#[tokio::test]
async fn stop_is_safe_to_repeat() {
    let extension = TasksExtension::from_env(|_| None);
    extension.start(FastMCP::new("s").handle()).await.unwrap();
    extension.stop().await;
    extension.stop().await;
    assert!(extension.live().is_none());
}

#[tokio::test]
async fn a_worker_retrying_an_invalid_stream_stops_on_shutdown() {
    let name = crate::ids::task_id();
    let docket = docket::Docket::builder(&name, "memory://")
        .connect()
        .await
        .unwrap();
    let mut redis = docket.redis().await.unwrap();
    let _: () = redis
        .set(format!("{name}:stream"), "invalid")
        .await
        .unwrap();
    let extension = TasksExtension::from_env(|_| None).name(&name);
    let (live, key) = pending(&extension, FastMCP::new("s")).await;
    let error = leg::enqueue(&live, &key, "anon:one:tool:report", 1)
        .await
        .unwrap_err();
    let record = live.store.read(&key).await.unwrap().unwrap();
    assert_eq!(record.outcome, Some(super::failed_outcome(&error)));
    let worker = live.worker.lock().unwrap().take().unwrap();

    extension.stop().await;
    tokio::time::timeout(Duration::from_secs(3), worker)
        .await
        .unwrap()
        .unwrap()
        .unwrap();

    assert!(extension.live().is_none());
}

async fn pending(
    extension: &TasksExtension,
    server: FastMCP,
) -> (std::sync::Arc<super::Live>, String) {
    extension.start(server.handle()).await.unwrap();
    let live = extension.live().unwrap();
    let key = live.store.record_key("anon", "one");
    let fields = [
        ("id", "one".to_owned()),
        ("base", "anon:one:tool:report".to_owned()),
        ("version", "1".to_owned()),
        ("state", "running".to_owned()),
        ("name", "report".to_owned()),
        ("poll", "1000".to_owned()),
        ("leg", "1".to_owned()),
        ("created", "1".to_owned()),
        ("updated", "1".to_owned()),
        (
            "snapshot",
            r#"{"requestId":1,"method":"tools/call","meta":{}}"#.to_owned(),
        ),
    ];
    live.store.create("anon", &key, &fields).await.unwrap();
    (live, key)
}

#[tokio::test]
async fn a_strike_refuses_a_leg_and_records_its_failure() {
    let extension = TasksExtension::from_env(|_| None);
    let (live, key) = pending(&extension, FastMCP::new("s")).await;
    live.store
        .docket
        .strike(docket::Strike::task::<leg::Leg>())
        .await
        .unwrap();

    let error = leg::enqueue(&live, &key, "anon:one:tool:report", 1)
        .await
        .unwrap_err();
    let record = live.store.read(&key).await.unwrap().unwrap();
    extension.stop().await;

    assert!(error.to_string().contains(leg::INTERRUPTED));
    assert_eq!(record.outcome, Some(super::failed_outcome(&error)));
}

#[tokio::test]
async fn a_worker_that_cannot_restore_the_snapshot_records_an_error() {
    let extension = TasksExtension::from_env(|_| None);
    let server = FastMCP::new("s").request_state_key("invalid");
    let (live, key) = pending(&extension, server).await;
    let base = "anon:one:tool:report";

    leg::enqueue(&live, &key, base, 1).await.unwrap();
    let execution = live.store.docket.execution(base).await.unwrap().unwrap();
    tokio::time::timeout(Duration::from_secs(5), execution.result())
        .await
        .unwrap()
        .unwrap();
    let record = live.store.read(&key).await.unwrap().unwrap();
    extension.stop().await;

    assert!(matches!(record.outcome,Some(Outcome::Error(error)) if error["code"] == -32603));
}

#[tokio::test]
async fn a_terminal_worker_error_reaches_the_supervisor() {
    let docket = docket::Docket::builder(crate::ids::task_id(), "memory://")
        .connect()
        .await
        .unwrap();
    let worker = docket::Worker::new(docket).concurrency(0);

    let stopped = super::run_worker(worker, fastmcp::CancellationToken::new()).await;

    assert!(matches!(stopped, Err(docket::Error::Invalid(_))));
}

#[rstest]
#[case::stateless("")]
#[case::with_state("invalid")]
#[tokio::test]
async fn a_resumed_task_without_its_tool_stores_a_failure(#[case] state: &str) {
    let extension = TasksExtension::from_env(|_| None);
    let (live, key) = pending(&extension, FastMCP::new("s")).await;
    let base = "anon:one:tool:report";
    let mut redis = live.store.docket.redis().await.unwrap();
    let _: usize = redis.hset(&key, "leg", "2").await.unwrap();
    let _: usize = redis.hset(&key, "request_state", state).await.unwrap();

    leg::enqueue(&live, &key, base, 2).await.unwrap();
    let execution = live
        .store
        .docket
        .execution(&crate::store::leg_key(base, 2))
        .await
        .unwrap()
        .unwrap();
    tokio::time::timeout(Duration::from_secs(5), execution.result())
        .await
        .unwrap()
        .unwrap();
    let record = live.store.read(&key).await.unwrap().unwrap();
    extension.stop().await;

    assert!(
        matches!(&record.outcome, Some(Outcome::Error(error)) if error["code"] == -32602),
        "{:?}",
        record.outcome
    );
}
