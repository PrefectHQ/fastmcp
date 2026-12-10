//! Runs the testserver as a child process serving Streamable HTTP.
//!
//! The server binds port 0, and the test reads the bound address from the
//! `listening on` line the server logs to standard error.  Closing the
//! server's standard input stops it, so it exits normally and writes its
//! coverage profile.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::process::Stdio;

use fastmcp::client::{Client, ClientError};
use serde_json::json;
use tokio::{
    io::{AsyncBufReadExt, BufReader},
    process::{Child, ChildStderr, Command},
};

fn testserver() -> Command {
    let mut command = Command::new(env!("CARGO_BIN_EXE_fastmcp-rs-testserver"));
    command
        .env("FASTMCP_TRANSPORT", "http")
        .env("FASTMCP_PORT", "0")
        .stdin(Stdio::piped())
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .kill_on_drop(true);
    command
}

/// Reads the server's log until it says where it listens, and returns that
/// URL.  The rest of the log is drained on a task, so the server never
/// blocks on a full pipe.
async fn listening_url(stderr: ChildStderr) -> String {
    let mut lines = BufReader::new(stderr).lines();
    let mut url = None;
    while url.is_none() {
        let line = lines.next_line().await.unwrap().unwrap();
        url = line
            .split_once("listening on ")
            .map(|(_, url)| url.to_owned());
    }
    tokio::spawn(async move { while let Ok(Some(_)) = lines.next_line().await {} });
    url.unwrap()
}

async fn start() -> (Child, String) {
    let mut child = testserver().spawn().unwrap();
    let url = listening_url(child.stderr.take().unwrap()).await;
    (child, url)
}

#[tokio::test]
async fn a_client_calls_a_tool_over_http_and_the_server_exits_cleanly() {
    let (mut child, url) = start().await;

    let client = Client::connect(url.as_str()).await.unwrap();
    let sum = client.call_tool("add", json!({"a": 2, "b": 3})).await;
    client.close().await.unwrap();
    drop(child.stdin.take());
    let status = child.wait().await.unwrap();

    assert_eq!(sum.unwrap().data::<i64>().unwrap(), 5);
    assert!(status.success(), "{status}");
}

#[tokio::test]
async fn a_client_reads_a_resource_a_prompt_and_a_skill_over_http() {
    let (mut child, url) = start().await;

    let client = Client::connect(url.as_str()).await.unwrap();
    let region = client.read_resource("config://region").await;
    let greeting = client.get_prompt("greet", json!({"name": "Ada"})).await;
    let review = client.read_skill("skill://review/SKILL.md").await;
    client.close().await.unwrap();
    drop(child.stdin.take());
    let status = child.wait().await.unwrap();

    let region = serde_json::to_value(region.unwrap().contents).unwrap();
    let greeting = serde_json::to_value(greeting.unwrap()).unwrap();
    assert_eq!(region[0]["text"], "eu-west");
    assert_eq!(
        greeting["messages"][0]["content"]["text"],
        "Say hello to Ada."
    );
    assert_eq!(review.unwrap().files()["checklist.md"], b"- Tests pass\n");
    assert!(status.success(), "{status}");
}

#[tokio::test]
async fn a_string_that_is_not_an_http_url_is_an_unsupported_target() {
    let error = Client::connect("stdio://server").await.unwrap_err();

    assert!(
        matches!(&error, ClientError::UnsupportedTarget(target) if target == "stdio://server"),
        "{error}"
    );
}
