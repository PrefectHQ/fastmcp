//! The worker cannot restore request-scoped injected tools.

use crate::harness;

use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::ToolInjectionMiddleware,
    protocol::{CallToolResponse, JsonObject},
    tools::{TaskConfig, Tool},
};
use fastmcp_tasks::TasksExtension;
use harness::{call, connect};
use rstest::rstest;
use serde_json::json;

fn injected(config: TaskConfig) -> FastMCP {
    let tool = Tool::new("report", |_: Context, _: JsonObject| async { "injected" }).task(config);
    FastMCP::new("s")
        .middleware(ToolInjectionMiddleware::new([tool]))
        .extension(TasksExtension::new())
}

#[tokio::test]
async fn a_direct_injection_shadows_a_registered_task() {
    let registry = Tool::new("report", |_: Context, _: JsonObject| async { "registry" }).task(true);
    let client = connect(&injected(TaskConfig::forbidden()).tool(registry)).await;

    let response = call(&client, "report", json!({})).await.unwrap();

    assert!(
        matches!(response, CallToolResponse::Complete(result) if result.content[0].as_text().unwrap().text == "injected")
    );
}

#[rstest]
#[case::required(TaskConfig::required())]
#[case::optional(TaskConfig::optional())]
#[tokio::test]
async fn an_injected_task_cannot_move_to_a_detached_worker(#[case] config: TaskConfig) {
    let client = connect(&injected(config)).await;

    let refused = call(&client, "report", json!({})).await;

    assert_eq!(refused.unwrap_err().0, -32602);
}

#[tokio::test]
async fn a_required_injection_cannot_run_directly() {
    let client = Client::connect(&injected(TaskConfig::required()))
        .await
        .unwrap();

    let refused = call(&client, "report", json!({})).await;

    assert_eq!(refused.unwrap_err().0, -32021);
}

#[tokio::test]
async fn an_optional_injection_still_supports_a_direct_client() {
    let client = Client::connect(&injected(TaskConfig::optional()))
        .await
        .unwrap();

    let response = call(&client, "report", json!({})).await.unwrap();

    assert!(
        matches!(response, CallToolResponse::Complete(result) if result.content[0].as_text().unwrap().text == "injected")
    );
}

#[tokio::test]
async fn a_mount_cannot_substitute_an_injection_on_the_worker() {
    let registry = Tool::new("report", |_: Context, _: JsonObject| async { "registry" }).task(true);
    let child = injected(TaskConfig::optional()).tool(registry);
    let owner = FastMCP::new("owner")
        .extension(TasksExtension::new())
        .mount(&child, Some("ns"));
    let client = connect(&owner).await;

    let id = harness::start(&client, "ns_report", json!({})).await;
    let task = harness::settle(&client, &id).await;

    assert_eq!(task["status"], "failed");
    assert_eq!(task["error"]["code"], -32602);
}
