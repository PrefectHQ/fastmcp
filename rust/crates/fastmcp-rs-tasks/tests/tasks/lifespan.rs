//! The extension's worker: its settings, what its stop does to running
//! tasks, and servers that share one docket.

use crate::harness;

use std::{sync::Arc, time::Duration};

use fastmcp::{Context, FastMCP, tools::Tool};
use fastmcp_tasks::TasksExtension;
use harness::{connect, get, settle, start};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::sync::Notify;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

/// A task tool that tells `started` when it runs, then runs until it is
/// cancelled.
fn forever(started: Arc<Notify>) -> Tool {
    Tool::new("forever", move |_: Context, _: Empty| {
        let started = Arc::clone(&started);
        async move {
            started.notify_one();
            std::future::pending::<String>().await
        }
    })
    .task(true)
}

fn quick() -> Tool {
    Tool::new("quick", |_: Context, _: Empty| async { "quick" }).task(true)
}

#[rstest]
#[case::retained(Duration::from_mins(15))]
// Docket rounds terminal retention down to whole seconds. A fractional
// second drops the execution as soon as the worker finishes.
#[case::expired(Duration::from_millis(950))]
#[tokio::test]
async fn a_stop_fails_the_running_tasks_and_another_server_reports_them(#[case] ttl: Duration) {
    let (name, started) = (harness::docket_name(), Arc::new(Notify::new()));
    let first = FastMCP::new("s")
        .tool(forever(Arc::clone(&started)))
        .extension(
            TasksExtension::new()
                .name(name.clone())
                .execution_ttl(ttl)
                .worker_name("first"),
        );
    let running = first.start().await.unwrap();
    let client = connect(&first).await;
    let id = start(&client, "forever", json!({})).await;
    tokio::time::timeout(Duration::from_secs(5), started.notified())
        .await
        .unwrap();
    client.close().await.unwrap();

    running.stop().await;
    let docket = docket::Docket::builder(&name, "memory://")
        .connect()
        .await
        .unwrap();
    let execution = docket
        .execution(&format!("anon:{id}:tool:forever"))
        .await
        .unwrap();
    assert_eq!(execution.is_some(), ttl.as_secs() > 0);
    let second = FastMCP::new("s")
        .tool(forever(Arc::default()))
        .extension(TasksExtension::new().name(name));
    let task = settle(&connect(&second).await, &id).await;

    assert_eq!(
        (
            &task["status"],
            &task["statusMessage"],
            &task["error"]["code"]
        ),
        (
            &json!("failed"),
            &json!("The task stopped before it finished."),
            &json!(-32603)
        )
    );
}

#[rstest]
#[case::concurrency(TasksExtension::new().concurrency(0), "concurrency, max_tasks, and max_tasks_per_caller must each be at least 1")]
#[case::max_tasks(TasksExtension::new().max_tasks(0), "concurrency, max_tasks, and max_tasks_per_caller must each be at least 1")]
#[case::per_caller(TasksExtension::new().max_tasks_per_caller(0), "concurrency, max_tasks, and max_tasks_per_caller must each be at least 1")]
#[case::ttl(TasksExtension::new().execution_ttl(Duration::ZERO), "the execution TTL must be at least one millisecond")]
#[case::sub_millisecond(TasksExtension::new().execution_ttl(Duration::from_micros(1)), "the execution TTL must be at least one millisecond")]
#[case::url(TasksExtension::new().url("nonsense://"), "")]
#[tokio::test]
async fn bad_settings_keep_the_server_from_starting(
    #[case] extension: TasksExtension,
    #[case] reason: &str,
) {
    let mcp = FastMCP::new("s").tool(quick()).extension(extension);

    let refused = mcp.start().await.unwrap_err();

    assert!(refused.to_string().contains(reason), "{refused}");
}

#[tokio::test]
async fn a_task_s_ttl_is_the_execution_ttl() {
    let extension = TasksExtension::default()
        .name(harness::docket_name())
        .url("memory://")
        .concurrency(1)
        .execution_ttl(Duration::from_secs(60));
    let client = connect(&FastMCP::new("s").tool(quick()).extension(extension)).await;

    let id = start(&client, "quick", json!({})).await;
    let task: Value = get(&client, &id).await.unwrap();

    assert_eq!(task["ttlMs"], 60_000);
}

#[tokio::test]
async fn a_broken_queue_refuses_the_call_without_returning_a_task_id() {
    use redis::AsyncCommands;

    let name = harness::docket_name();
    let docket = docket::Docket::builder(&name, "memory://")
        .connect()
        .await
        .unwrap();
    let mcp = FastMCP::new("s")
        .tool(quick())
        .extension(TasksExtension::new().name(&name).url("memory://"));
    let client = connect(&mcp).await;
    let mut redis = docket.redis().await.unwrap();
    // The worker cannot enqueue a leg when the stream has the wrong type.
    let _: () = redis
        .set(format!("{name}:stream"), "unavailable")
        .await
        .unwrap();

    let result = harness::call(&client, "quick", json!({})).await;

    assert_eq!(
        result.unwrap_err(),
        (
            -32603,
            "The background task store failed; try again.".to_owned()
        )
    );
}

#[rstest]
#[case::call("tools/call","quick",json!({"name":"quick","arguments":{}}),-32603)]
#[case::get("tasks/get","one",json!({"taskId":"one"}),-32602)]
#[case::update("tasks/update","one",json!({"taskId":"one","inputResponses":{}}),-32602)]
#[case::cancel("tasks/cancel","one",json!({"taskId":"one"}),-32602)]
#[tokio::test]
async fn an_unstarted_service_refuses_task_requests(
    #[case] method: &str,
    #[case] name: &str,
    #[case] params: Value,
    #[case] code: i32,
) {
    let mcp = FastMCP::new("s")
        .auth(harness::Users)
        .tool(quick())
        .extension(TasksExtension::new());
    let service = mcp.http_service().unwrap();

    let refused = harness::request(&service, "alice", method, name, params).await;

    assert_eq!(refused["error"]["code"], code, "{refused}");
}

#[tokio::test]
async fn the_worker_can_cancel_a_task_waiting_on_an_in_process_read() {
    use fastmcp::resources::{Params, Resource};
    let started = Arc::new(Notify::new());
    let ready = started.clone();
    let resource = Resource::new("data://slow", move |_: Context, _: Params| {
        let ready = ready.clone();
        async move {
            ready.notify_one();
            std::future::pending::<String>().await
        }
    })
    .unwrap();
    let tool = Tool::new("read", |ctx: Context, _: Empty| async move {
        ctx.read_resource("data://slow").await.is_ok()
    })
    .task(true);
    let server = FastMCP::new("s")
        .resource(resource)
        .tool(tool)
        .extension(TasksExtension::new());
    let running = server.start().await.unwrap();
    let client = connect(&server).await;
    start(&client, "read", json!({})).await;
    let deadline = Duration::from_secs(5);
    tokio::time::timeout(deadline, started.notified())
        .await
        .unwrap();
    client.close().await.unwrap();
    tokio::time::timeout(deadline, running.stop())
        .await
        .unwrap();
}
