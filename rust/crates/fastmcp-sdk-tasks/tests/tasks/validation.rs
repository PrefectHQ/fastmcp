//! A schema can be stricter than the handler's deserializer.

use fastmcp::{
    Context, FastMCP,
    protocol::CallToolResponse,
    tools::{TaskConfig, Tool},
};
use fastmcp_tasks::TasksExtension;
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

use crate::harness::{call, connect, docket_name};

#[derive(Deserialize, JsonSchema)]
struct Batch {
    #[schemars(range(min = 10))]
    size: i32,
}

#[rstest]
#[case::clear(false)]
#[case::masked(true)]
#[tokio::test]
async fn an_invalid_task_never_runs_inline(#[case] mask: bool) {
    let tool = Tool::new("batch", |_: Context, batch: Batch| async move {
        batch.size.to_string()
    })
    .task(TaskConfig::required());
    let mcp = FastMCP::new("s")
        .mask_error_details(mask)
        .tool(tool)
        .extension(TasksExtension::new().name(docket_name()));
    let client = connect(&mcp).await;

    let response = call(&client, "batch", json!({"size": 1})).await.unwrap();

    let CallToolResponse::Complete(result) = response else {
        panic!("expected an immediate validation error, got {response:?}");
    };
    // Schema errors are safe for the client even when the server masks
    // unexpected errors, so the caller can correct the arguments.
    assert_eq!(
        result.content[0].as_text().unwrap().text,
        r#"invalid arguments: "size" must be at least 10"#
    );
    assert_eq!(result.is_error, Some(true));
}
