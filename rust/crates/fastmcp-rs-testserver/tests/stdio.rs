//! Runs the testserver as a child process and talks to it over stdio.
//!
//! Every test that starts the server ends with `client.close().await`,
//! which closes the server's standard input and waits for it to exit.
//! Dropping the client instead kills the server, and a killed process
//! writes no coverage profile.

use fastmcp::client::{Client, ClientError};
use serde_json::json;
use tokio::process::Command;

fn testserver() -> Command {
    let mut command = Command::new(env!("CARGO_BIN_EXE_fastmcp-rs-testserver"));
    command.env("FASTMCP_TRANSPORT", "stdio");
    command
}

#[tokio::test]
async fn a_client_calls_tools_over_stdio() {
    let client = Client::connect(testserver()).await.unwrap();

    let sum = client.call_tool("add", json!({"a": 2, "b": 3})).await;
    let echoed = client.call_tool("echo", json!({"text": "hi"})).await;
    let server = client.server_info().unwrap().name.clone();
    client.close().await.unwrap();

    assert_eq!(server, "testserver");
    assert_eq!(sum.unwrap().data::<i64>().unwrap(), 5);
    assert_eq!(echoed.unwrap().text(), Some("hi"));
}

#[tokio::test]
async fn a_command_that_does_not_exist_is_a_spawn_error() {
    let command = Command::new("fastmcp-rs-testserver-that-does-not-exist");

    let error = Client::connect(command).await.unwrap_err();

    assert!(matches!(error, ClientError::Spawn(_)), "{error}");
}
