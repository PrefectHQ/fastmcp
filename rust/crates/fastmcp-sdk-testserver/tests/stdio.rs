//! Failures to start a server over stdio.  `matrix.rs` runs the testserver
//! over stdio.

use fastmcp::client::{Client, ClientError};
use tokio::process::Command;

#[tokio::test]
async fn a_command_that_does_not_exist_is_a_spawn_error() {
    let command = Command::new("fastmcp-sdk-testserver-that-does-not-exist");

    let error = Client::connect(command).await.unwrap_err();

    assert!(matches!(error, ClientError::Spawn(_)), "{error}");
}
