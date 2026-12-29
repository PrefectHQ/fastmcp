//! The docket engine that tasks run on builds and opens on every platform.

use docket::Docket;

#[tokio::test]
async fn a_memory_docket_opens_empty() {
    let docket = Docket::connect("fastmcp-tasks-test", "memory://docket-opens")
        .await
        .unwrap();

    let snapshot = docket.snapshot().await.unwrap();

    assert_eq!(snapshot.total_tasks, 0);
}
