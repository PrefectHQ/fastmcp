//! The limits on how many tasks the server and each caller hold, and the
//! checks that refuse a call before it makes a task.

use crate::harness;

use axum::{
    body::Body,
    http::{Request, StatusCode},
};
use fastmcp::{Context, FastMCP, tools::Tool};
use fastmcp_tasks::TasksExtension;
use harness::{Users, call, connect, request, start};
use http_body_util::BodyExt;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;
use tower::ServiceExt;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

/// A task tool that runs until it is cancelled, so its tasks stay held.
fn forever() -> Tool {
    Tool::new("forever", |_: Context, _: Empty| {
        std::future::pending::<String>()
    })
    .task(true)
}

fn server(extension: TasksExtension) -> FastMCP {
    FastMCP::new("s")
        .tool(forever())
        .extension(extension.name(harness::docket_name()))
}

#[tokio::test]
async fn the_server_holds_at_most_max_tasks() {
    let client = connect(&server(TasksExtension::new().max_tasks(2))).await;
    start(&client, "forever", json!({})).await;
    start(&client, "forever", json!({})).await;

    let refused = call(&client, "forever", json!({})).await;

    assert_eq!(
        refused.unwrap_err(),
        (
            -32000,
            "Too many background tasks on this server: it holds 2, the most it may. Try again when some have ended and expired.".to_owned()
        )
    );
}

#[tokio::test]
async fn each_caller_holds_at_most_max_tasks_per_caller() {
    let mcp = server(TasksExtension::new().max_tasks_per_caller(1)).auth(Users);
    let running = mcp.start().await.unwrap();
    let service = mcp.http_service().unwrap();
    let run = |token| {
        request(
            &service,
            token,
            "tools/call",
            "forever",
            json!({"name": "forever", "arguments": {}}),
        )
    };
    let first = run("alice").await;

    let again = run("alice").await;
    let other = run("bob").await;
    running.stop().await;

    assert_eq!(first["result"]["resultType"], "task");
    assert_eq!(again["error"]["code"], -32000);
    assert_eq!(
        again["error"]["message"],
        "Too many background tasks for this caller: it holds 1, the most it may. Try again when some have ended and expired."
    );
    assert_eq!(other["result"]["resultType"], "task");
}

#[derive(Deserialize, JsonSchema)]
struct Regional {
    #[expect(dead_code, reason = "only the schema and the headers use it")]
    #[schemars(extend("x-mcp-header" = "Region"))]
    region: String,
}

/// A `tools/call` of `regional` in region `eu`, over HTTP, with the
/// `Mcp-Param-Region` header `region`.
fn call_regional(region: &str) -> Request<Body> {
    let meta = json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": { "name": "test", "version": "1" },
        "io.modelcontextprotocol/clientCapabilities": {
            "extensions": { "io.modelcontextprotocol/tasks": {} }
        },
    });
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": { "_meta": meta, "name": "regional", "arguments": { "region": "eu" } },
    });
    Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/call")
        .header("mcp-name", "regional")
        .header("mcp-param-region", region)
        .body(Body::from(body.to_string()))
        .unwrap()
}

#[tokio::test]
async fn a_call_whose_header_does_not_match_makes_no_task() {
    let regional = Tool::new("regional", |_: Context, _: Regional| {
        std::future::pending::<String>()
    })
    .task(true);
    let mcp = FastMCP::new("s").tool(regional).extension(
        TasksExtension::new()
            .name(harness::docket_name())
            .max_tasks(1),
    );
    let running = mcp.start().await.unwrap();
    let service = mcp.http_service().unwrap();

    let mismatched = service
        .clone()
        .oneshot(call_regional("us"))
        .await
        .unwrap()
        .status();
    let matching = service.oneshot(call_regional("eu")).await.unwrap();
    let (status, body) = (
        matching.status(),
        matching.into_body().collect().await.unwrap(),
    );
    let body = String::from_utf8(body.to_bytes().to_vec()).unwrap();
    running.stop().await;

    assert_eq!(
        (mismatched, status, body.contains(r#""resultType":"task""#)),
        (StatusCode::BAD_REQUEST, StatusCode::OK, true),
        "{body}"
    );
}
