//! Stops the testserver serving Streamable HTTP with a signal, as a
//! terminal or a container runtime would.
//!
//! These tests run only on Unix.  Windows has no SIGTERM, and Windows sends
//! Ctrl-C to every process attached to a console, so a test cannot send it
//! to one child without also stopping the test runner.

#![cfg(unix)]
#![expect(
    clippy::expect_used,
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{process::Stdio, time::Duration};

use tokio::{
    io::{AsyncBufReadExt, BufReader},
    process::{ChildStderr, Command},
    time::timeout,
};

const PROCESS_TIMEOUT: Duration = Duration::from_secs(10);

fn testserver() -> Command {
    let mut command = Command::new(env!("CARGO_BIN_EXE_fastmcp-sdk-testserver"));
    command
        .env("FASTMCP_TRANSPORT", "http")
        .env("FASTMCP_PORT", "0")
        .stdin(Stdio::piped())
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .kill_on_drop(true);
    command
}

/// Reads the server's log until it says it is listening, which it logs
/// after it has installed its signal handlers.  The rest of the log is
/// drained on a task, so the server never blocks on a full pipe.
async fn listening(stderr: ChildStderr) {
    let mut lines = BufReader::new(stderr).lines();
    while !lines
        .next_line()
        .await
        .unwrap()
        .expect("server closed stderr before reporting readiness")
        .contains("listening on ")
    {}
    tokio::spawn(async move { while let Ok(Some(_)) = lines.next_line().await {} });
}

/// Asserts that the server exits successfully after receiving `signal`.
///
/// `Child::wait` closes any stdin handle it owns. Hold that handle open
/// until the server exits so stdin EOF cannot stop the server first.
async fn assert_stops_by(signal: &str) {
    let mut child = testserver().spawn().unwrap();
    timeout(PROCESS_TIMEOUT, listening(child.stderr.take().unwrap()))
        .await
        .expect("server did not start listening");
    let pid = child.id().unwrap().to_string();
    let stdin = child.stdin.take().unwrap();
    let exited = timeout(PROCESS_TIMEOUT, async {
        let sent = Command::new("kill")
            .args(["-s", signal, &pid])
            .kill_on_drop(true)
            .status()
            .await
            .unwrap();
        assert!(sent.success(), "could not send SIG{signal}: {sent}");
        child.wait().await.unwrap()
    })
    .await
    .expect("server did not exit after sending the signal");
    drop(stdin);
    assert!(
        exited.success(),
        "server exited after SIG{signal}: {exited}"
    );
}

#[tokio::test]
async fn sigterm_stops_the_server_cleanly() {
    assert_stops_by("TERM").await;
}

#[tokio::test]
async fn sigint_stops_the_server_cleanly() {
    assert_stops_by("INT").await;
}
