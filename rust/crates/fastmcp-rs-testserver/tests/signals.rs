//! Stops the testserver serving Streamable HTTP with a signal, as a
//! terminal or a container runtime would.
//!
//! These tests run only on Unix.  Windows has no SIGTERM, and Windows sends
//! Ctrl-C to every process attached to a console, so a test cannot send it
//! to one child without also stopping the test runner.

#![cfg(unix)]
#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::process::Stdio;

use tokio::{
    io::{AsyncBufReadExt, BufReader},
    process::{ChildStderr, Command},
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

/// Reads the server's log until it says it is listening, which it logs
/// after it has installed its signal handlers.  The rest of the log is
/// drained on a task, so the server never blocks on a full pipe.
async fn listening(stderr: ChildStderr) {
    let mut lines = BufReader::new(stderr).lines();
    while !lines
        .next_line()
        .await
        .unwrap()
        .unwrap()
        .contains("listening on ")
    {}
    tokio::spawn(async move { while let Ok(Some(_)) = lines.next_line().await {} });
}

/// Starts the server, sends it `signal` once it listens, and returns
/// whether the signal was sent and whether the server then exited with
/// success.
async fn stopped_by(signal: &str) -> (bool, bool) {
    let mut child = testserver().spawn().unwrap();
    listening(child.stderr.take().unwrap()).await;
    let pid = child.id().unwrap().to_string();

    let sent = Command::new("kill")
        .args(["-s", signal, &pid])
        .status()
        .await;
    let exited = child.wait().await;

    (sent.unwrap().success(), exited.unwrap().success())
}

#[tokio::test]
async fn sigterm_stops_the_server_cleanly() {
    assert_eq!(stopped_by("TERM").await, (true, true));
}

#[tokio::test]
async fn sigint_stops_the_server_cleanly() {
    assert_eq!(stopped_by("INT").await, (true, true));
}
