//! `#[tool]` in a package that renames the `fastmcp-rs` dependency to `fm`.

use fm::{FastMCP, client::Client, tool, tools};
use serde_json::json;

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

#[tokio::test]
async fn a_tool_expands_against_the_renamed_crate() {
    let client = Client::connect(&FastMCP::new("renamed").tools(tools![add]))
        .await
        .unwrap();

    let result = client
        .call_tool("add", json!({ "a": 2, "b": 3 }))
        .await
        .unwrap();

    assert_eq!(result.data::<i64>().unwrap(), 5);
    client.close().await.unwrap();
}
