//! The Rust client against a Python `FastMCP` server that requires a bearer
//! token and asks the client for input.  The server is
//! `interop/client_python_server.py`, run with `uv run --script`, which
//! installs the `fastmcp` version pinned in the script.  Every test here is
//! ignored because it needs uv and network access; `just interop` runs them.

#![cfg(feature = "http-client")]
#![expect(
    deprecated,
    clippy::unwrap_used,
    reason = "the tests use the deprecated sampling and roots protocol, and fail the way test helpers do"
)]

use std::{future::Future, process::Stdio, time::Duration};

use fastmcp::{
    client::Client,
    protocol::{
        CreateMessageRequestParams, CreateMessageResult, ElicitRequestParams, ElicitResult,
        ElicitationAction, Role, Root, SamplingMessage, SamplingMessageContentBlock,
    },
};
use serde_json::json;
use tokio::{
    io::{AsyncBufReadExt, BufReader},
    process::{Child, ChildStdin, Command},
};

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/client_python_server.py"
);

/// Bounds a run whose first uv call downloads Python's `fastmcp`.
async fn bounded<T>(run: impl Future<Output = T>) -> T {
    tokio::time::timeout(Duration::from_secs(180), run)
        .await
        .unwrap()
}

/// A running Python server.  It stops when `stdin` closes, so dropping
/// this stops it, even when a test fails.
struct Python {
    url: String,
    _stdin: ChildStdin,
    _child: Child,
}

/// Starts the Python server and reads the port it prints first.
async fn start() -> Python {
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    let mut child = command.spawn().unwrap();
    let stdout = child.stdout.take().unwrap();
    let mut port = String::new();
    bounded(BufReader::new(stdout).read_line(&mut port))
        .await
        .unwrap();
    Python {
        url: format!("http://127.0.0.1:{}/mcp", port.trim()),
        _stdin: child.stdin.take().unwrap(),
        _child: child,
    }
}

async fn answer_with_blue(_: ElicitRequestParams) -> ElicitResult {
    ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "value": "blue" }))
}

/// A model that answers every sampling request with its first message.
async fn echo(
    request: CreateMessageRequestParams,
) -> Result<CreateMessageResult, fastmcp::ProtocolError> {
    let prompt = request.messages[0]
        .content
        .first()
        .and_then(|block| block.as_text())
        .map_or_default(|text| text.text.clone());
    let content = SamplingMessageContentBlock::text(format!("echo {prompt}"));
    let message = SamplingMessage::new(Role::Assistant, content);
    Ok(CreateMessageResult::new(message, "stub".to_owned()))
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_python_server_refuses_a_client_without_the_token() {
    let python = start().await;

    let error = bounded(Client::connect(python.url.as_str()))
        .await
        .unwrap_err();

    assert!(error.to_string().contains("Auth required"), "{error}");
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_rust_client_answers_the_python_servers_requests() {
    let python = start().await;
    let client = bounded(
        Client::builder()
            .bearer_token("s3cret")
            .on_sampling(echo)
            .on_elicitation(answer_with_blue)
            .roots([Root::new("file:///work").with_name("work")])
            .connect(python.url.as_str()),
    )
    .await
    .unwrap();

    let sampled = bounded(client.call_tool("sample", json!({ "prompt": "hello" }))).await;
    let asked = bounded(client.call_tool("ask", json!({ "question": "Colour?" }))).await;
    let roots = bounded(client.call_tool("roots", json!({}))).await;

    // Python also sends a tool's string result as structured content, so the
    // text block is the answer to compare.
    let texts: Vec<_> = [&sampled, &asked, &roots]
        .map(|result| result.as_ref().unwrap().text().unwrap().to_owned())
        .into();
    assert_eq!(
        (texts, client.instructions()),
        (
            ["echo hello", "accept: blue", "file:///work"]
                .map(str::to_owned)
                .into(),
            Some("Served by Python FastMCP.")
        )
    );
    client.close().await.unwrap();
}
