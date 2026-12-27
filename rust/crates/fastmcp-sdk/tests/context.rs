//! What a tool sends a client that did not ask for log messages.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp::{
    Context, FastMCP,
    client::{Client, ClientBuilder},
    tools::Tool,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::sync::mpsc;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

async fn call(tool: Tool, builder: ClientBuilder) {
    let client = builder
        .connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();
    client.call_tool("chatty", json!({})).await.unwrap();
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_client_without_a_log_handler_is_sent_no_messages() {
    let (tx, mut rx) = mpsc::unbounded_channel::<Value>();
    let builder = Client::builder().on_progress(move |_| drop(tx.send(json!("progress"))));
    let quiet = Tool::new("chatty", |ctx: Context, _: Empty| async move {
        ctx.error("dropped").await;
        ctx.report_progress(1.0, None, None).await;
    });

    call(quiet, builder).await;

    assert_eq!(rx.recv().await, Some(json!("progress")));
}

#[tokio::test]
async fn a_server_declares_the_logging_capability() {
    let client = Client::connect(&FastMCP::new("s")).await.unwrap();

    let declared = client.server_capabilities().logging.is_some();

    client.close().await.unwrap();
    assert!(declared);
}
