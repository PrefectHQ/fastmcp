//! Task tools that a mounted server serves: the parent's extension runs
//! them, the child's does not run them again, and a parent without the
//! extension does not serve them.

use crate::harness;

use fastmcp::{
    Context, FastMCP,
    auth::require_scopes,
    client::Client,
    protocol::CallToolResponse,
    providers::Namespace,
    tools::{TaskConfig, Tool},
    transforms::{ToolTransform, ToolTransformConfig},
};
use fastmcp_tasks::TasksExtension;
use harness::{call, connect, result_text, settle, start};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn report(task: impl Into<TaskConfig>) -> Tool {
    Tool::new("report", |_: Context, _: Empty| async { "the report" }).task(task)
}

fn tasks() -> TasksExtension {
    TasksExtension::new().name(harness::docket_name())
}

/// A parent with the tasks extension that mounts `child` under `ns`.
fn parent(child: &FastMCP) -> FastMCP {
    FastMCP::new("parent")
        .extension(tasks())
        .mount(child, Some("ns"))
}

#[rstest]
#[case::child_without_the_extension(FastMCP::new("child").tool(report(true)))]
#[case::child_with_its_own(FastMCP::new("child").tool(report(true)).extension(tasks()))]
#[tokio::test]
async fn the_parent_runs_a_child_s_task_tool_once(#[case] child: FastMCP) {
    let client = connect(&parent(&child)).await;

    let id = start(&client, "ns_report", json!({})).await;
    let task = settle(&client, &id).await;

    assert_eq!(
        (&task["status"], result_text(&task)),
        (&json!("completed"), "the report")
    );
}

#[rstest]
#[case::renamed(FastMCP::new("parent").extension(tasks()).mount_with_tool_names(
    &FastMCP::new("child").tool(report(true)), None, [("report", "summary")]
), "summary")]
#[case::nested(FastMCP::new("parent").extension(tasks()).mount(
    &FastMCP::new("middle").mount(&FastMCP::new("child").tool(report(true)), Some("in")), Some("out")
), "out_in_report")]
#[tokio::test]
async fn a_renamed_or_nested_tool_keeps_its_mode(#[case] mcp: FastMCP, #[case] name: &str) {
    let client = connect(&mcp).await;

    let id = start(&client, name, json!({})).await;

    assert_eq!(result_text(&settle(&client, &id).await), "the report");
}

#[tokio::test]
async fn a_child_s_forbidden_tool_runs_at_once() {
    let client = connect(&parent(&FastMCP::new("child").tool(report(false)))).await;

    let response = call(&client, "ns_report", json!({})).await.unwrap();

    assert!(matches!(response, CallToolResponse::Complete(_)));
}

#[tokio::test]
async fn a_child_s_hidden_task_tool_answers_as_an_unknown_tool_does() {
    let hidden = report(TaskConfig::required()).auth(require_scopes(["admin"]));
    let client = connect(&parent(&FastMCP::new("child").tool(hidden))).await;

    let (hidden, unknown) = (
        call(&client, "ns_report", json!({})).await.unwrap_err(),
        call(&client, "ns_nothing", json!({})).await.unwrap_err(),
    );

    assert_eq!(
        (hidden.0, hidden.1.replace("ns_report", "X")),
        (unknown.0, unknown.1.replace("ns_nothing", "X"))
    );
}

#[tokio::test]
async fn a_parent_without_the_extension_does_not_serve_a_child_s_task_tool() {
    let child = FastMCP::new("child").tool(report(true)).extension(tasks());
    let mcp = FastMCP::new("parent").mount(&child, Some("ns"));

    let refused = Client::connect(&mcp).await;

    assert!(
        refused
            .unwrap_err()
            .to_string()
            .contains("the server has none")
    );
}

#[tokio::test]
async fn child_middleware_can_revoke_a_mounted_result() {
    use fastmcp::auth::{AuthCheck, AuthContext, AuthMiddleware};
    use std::sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    };

    let allowed = Arc::new(AtomicBool::new(true));
    let permission = Arc::clone(&allowed);
    let check = AuthCheck::new(move |_: &AuthContext<'_>| permission.load(Ordering::SeqCst));
    let child = FastMCP::new("child")
        .tool(report(true))
        .middleware(AuthMiddleware::new(check));
    let client = connect(&parent(&child)).await;
    let id = start(&client, "ns_report", json!({})).await;
    assert_eq!(result_text(&settle(&client, &id).await), "the report");

    allowed.store(false, Ordering::SeqCst);

    assert_eq!(
        harness::get(&client, &id).await.unwrap_err(),
        (
            -32603,
            "Component not found for task: tool:ns_report".to_owned()
        )
    );
}

#[tokio::test]
async fn a_default_mount_keeps_its_worker_and_records_separate() {
    let child = FastMCP::new("child")
        .tool(report(true))
        .extension(TasksExtension::default());
    let owner = FastMCP::new("parent")
        .extension(TasksExtension::default())
        .mount(&child, Some("ns"));
    let child_client = connect(&child).await;
    let client = connect(&owner).await;

    let id = start(&client, "ns_report", json!({})).await;
    let done = settle(&client, &id).await;

    assert_eq!(result_text(&done), "the report");
    assert_eq!(
        harness::get(&child_client, &id).await.unwrap_err(),
        (-32602, format!("Task {id} not found"))
    );
}

#[tokio::test]
async fn a_task_follows_a_child_rename_and_a_parent_namespace() {
    let config = ToolTransformConfig::new().name("summary");
    let child = FastMCP::new("child")
        .tool(report(TaskConfig::required()))
        .add_transform(ToolTransform::new([("report", config)]).unwrap());
    let server = parent(&child).add_transform(Namespace::new("outer"));
    let client = connect(&server).await;

    let id = start(&client, "outer_ns_summary", json!({})).await;
    let task = settle(&client, &id).await;

    assert_eq!(task["status"], "completed");
    assert_eq!(result_text(&task), "the report");
    assert_eq!(
        task["result"]["structuredContent"],
        json!({"result": "the report"})
    );
}
