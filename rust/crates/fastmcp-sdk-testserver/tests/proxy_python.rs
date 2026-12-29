//! Rust and Python `FastMCP` 4.2.8 serve each other's tools over stdio.
//! The reverse direction runs the real testserver binary, so stdout only
//! carries MCP messages. Run both tests with `just interop`.

use std::{process::Command, time::Duration};

use fastmcp::{client::Client, create_proxy};
use serde_json::json;

fn python() -> Command {
    let mut command = std::env::var_os("FASTMCP_PROXY_TEST_PYTHON").map_or_else(
        || {
            let mut uv = Command::new("uv");
            uv.args(["run", "--quiet", "--script"]);
            uv
        },
        Command::new,
    );
    command.env("TMPDIR", std::env::temp_dir());
    command.arg(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../interop/server_proxy_python.py"
    ));
    command
}

#[tokio::test]
#[ignore = "needs Python FastMCP 4.2.8, run with just interop"]
async fn python_behind_rust() {
    let proxy = create_proxy(python());
    let client = Client::connect(&proxy).await.unwrap();
    let result = tokio::time::timeout(
        Duration::from_secs(90),
        client.call_tool("forecast", json!({"city":"Oslo"})),
    )
    .await
    .unwrap()
    .unwrap();
    assert_eq!(result.text(), Some("sunny in Oslo"));
    client.close().await.unwrap();
}

#[tokio::test]
#[ignore = "needs Python FastMCP 4.2.8, run with just interop"]
async fn rust_behind_python() {
    let mut command = python();
    command.arg(env!("CARGO_BIN_EXE_fastmcp-sdk-testserver"));
    let client = Client::builder()
        .init_timeout(Duration::from_secs(90))
        .timeout(Duration::from_secs(30))
        .connect(command)
        .await
        .unwrap();
    let result = client
        .call_tool("echo", json!({"text":"round trip"}))
        .await
        .unwrap();
    assert_eq!(result.text(), Some("round trip"));
    client.close().await.unwrap();
}
