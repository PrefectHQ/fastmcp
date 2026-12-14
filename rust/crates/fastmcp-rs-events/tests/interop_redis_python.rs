//! A Python server and a Rust server share one Redis event log: each reads
//! what the other appends.  The Python side is
//! `interop/events_redis_python.py`, run with `uv run --script`, which
//! installs the versions pinned in the script.  Every test here is ignored
//! because it needs uv, network access, and Redis; `just interop` runs
//! them.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod support;

use std::{
    process::Stdio,
    time::{Duration, UNIX_EPOCH},
};

use fastmcp::protocol::JsonObject;
use fastmcp_events::{EventLog, Record, RedisEventLog};
use serde_json::{Value, json};
use support::{redis_url, unique};
use tokio::process::Command;

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/events_redis_python.py"
);

/// Runs the script with `args` and decodes the JSON it prints.  A run
/// bounds the first uv call, which downloads Python's `fastmcp-events`.
async fn python(args: &[&str]) -> Value {
    let mut uv = Command::new("uv");
    uv.args(["run", "--quiet", "--script", SCRIPT])
        .args(args)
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

fn object(value: Value) -> JsonObject {
    let Value::Object(object) = value else {
        unreachable!("the tests build objects")
    };
    object
}

#[tokio::test]
#[ignore = "needs uv, network access, and Redis; run with `just interop`"]
async fn rust_reads_what_python_appends() {
    let Some(url) = redis_url() else { return };
    let name = unique();
    let log = RedisEventLog::connect(&url).await.unwrap().name(&name);

    let start = python(&["append", &url, &name, "commit"]).await;
    let read = log
        .read("commit", start.as_str().unwrap(), 10)
        .await
        .unwrap();

    let events: Vec<(String, JsonObject, Option<JsonObject>)> = read
        .entries
        .into_iter()
        .map(|e| (e.record.id, e.record.data, e.record.meta))
        .collect();
    assert_eq!(
        (events, read.truncated),
        (
            vec![
                ("py1".to_owned(), object(json!({"n": 1})), None),
                (
                    "py2".to_owned(),
                    object(json!({"n": 2})),
                    Some(object(json!({"k": "v"})))
                ),
            ],
            false
        )
    );
}

#[tokio::test]
#[ignore = "needs uv, network access, and Redis; run with `just interop`"]
async fn python_reads_what_rust_appends() {
    let Some(url) = redis_url() else { return };
    let name = unique();
    let log = RedisEventLog::connect(&url).await.unwrap().name(&name);
    let start = log.head("commit").await.unwrap();
    log.append(
        "commit",
        Record {
            id: "rs1".to_owned(),
            timestamp: UNIX_EPOCH + Duration::from_micros(1_796_961_574_123_456),
            data: object(json!({"repo": "api"})),
            meta: Some(object(json!({"k": 1}))),
        },
    )
    .await
    .unwrap();

    let read = python(&["read", &url, &name, "commit", &start]).await;

    assert_eq!(
        read,
        json!({
            "events": [{
                "id": "rs1",
                "data": {"repo": "api"},
                "timestamp": "2026-12-11T03:59:34.123456+00:00",
                "meta": {"k": 1},
            }],
            "truncated": false,
        })
    );
}
