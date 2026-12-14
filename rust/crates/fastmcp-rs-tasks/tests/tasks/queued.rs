//! A queued call must still be eligible for task execution when the worker starts it.

use crate::harness;
#[path = "queued/lifecycle.rs"]
mod lifecycle;

use std::{
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    time::Duration,
};

use fastmcp::{
    Context, FastMCP, ServerHandle, client::Client, middleware::RequestError, protocol,
    providers::Provider, tools::Tool,
};
use fastmcp_tasks::TasksExtension;
use harness::{connect, settle, start};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;
use tokio::sync::Notify;

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn blocker(running: Arc<Notify>, release: Arc<Notify>) -> Tool {
    Tool::new("block", move |_: Context, _: Empty| {
        let (running, release) = (Arc::clone(&running), Arc::clone(&release));
        async move {
            running.notify_one();
            release.notified().await;
            "done"
        }
    })
    .task(true)
}

fn forbidden(ran: Arc<AtomicBool>) -> Tool {
    Tool::new("report", move |_: Context, _: Empty| {
        let ran = Arc::clone(&ran);
        async move {
            ran.store(true, Ordering::SeqCst);
            "forbidden"
        }
    })
}

struct Queued {
    docket: docket::Docket,
    blocker: String,
    client: Client,
    registry: ServerHandle,
    release: Arc<Notify>,
    id: String,
}

/// One worker is busy until the test replaces the queued tool.
async fn queued(mounted: bool) -> Queued {
    queued_with_ttl(mounted, Duration::from_mins(15)).await
}

async fn queued_with_ttl(mounted: bool, ttl: Duration) -> Queued {
    let running = Arc::new(Notify::new());
    let release = Arc::new(Notify::new());

    let docket = docket::Docket::builder(harness::docket_name(), "memory://")
        .connect()
        .await
        .unwrap();
    let server = FastMCP::new("owner")
        .extension(
            TasksExtension::new()
                .name(docket.name())
                .execution_ttl(ttl)
                .max_tasks(2)
                .concurrency(1),
        )
        .tool(blocker(Arc::clone(&running), Arc::clone(&release)));
    let original = Tool::new("report", |_: Context, _: Empty| async { "old" }).task(true);
    let (owner, registry, name) = if mounted {
        let child = FastMCP::new("child").tool(original);
        (
            server.mount(&child, Some("ns")),
            child.handle(),
            "ns_report",
        )
    } else {
        let handle = server.handle();
        (server.tool(original), handle, "report")
    };
    let client = connect(&owner).await;
    let blocker = start(&client, "block", json!({})).await;
    tokio::time::timeout(Duration::from_secs(5), running.notified())
        .await
        .unwrap();
    let id = start(&client, name, json!({})).await;

    Queued {
        docket,
        blocker,
        client,
        registry,
        release,
        id,
    }
}

impl Queued {
    async fn finish(&self) -> serde_json::Value {
        self.release.notify_one();
        settle(&self.client, &self.id).await
    }
}

#[rstest]
#[case::local(false)]
#[case::mounted(true)]
#[tokio::test]
async fn a_forbidden_replacement_never_runs_as_a_task(#[case] mounted: bool) {
    let job = queued(mounted).await;
    let ran = Arc::new(AtomicBool::new(false));

    job.registry.add_tool(forbidden(Arc::clone(&ran))).unwrap();
    let result = job.finish().await;

    assert!(!ran.load(Ordering::SeqCst));
    assert_eq!(result["status"], "failed");
}

struct DirectOnly(Arc<AtomicBool>);

impl Provider for DirectOnly {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        let tool = protocol::Tool::new("report", "Direct report", Arc::default());
        std::future::ready(Ok(vec![tool]))
    }

    fn call_tool(
        &self,
        _: protocol::CallToolRequestParams,
        _: Context,
    ) -> impl Future<Output = Result<Option<protocol::CallToolResponse>, RequestError>> + Send {
        self.0.store(true, Ordering::SeqCst);
        std::future::ready(Err(RequestError::new("called a direct-only provider")))
    }
}

#[tokio::test]
async fn a_provider_cannot_inherit_another_tools_task_permission() {
    let job = queued(false).await;
    let ran = Arc::new(AtomicBool::new(false));

    job.registry.remove_tool("report");
    job.registry
        .add_provider(DirectOnly(Arc::clone(&ran)), None);
    let result = job.finish().await;

    assert!(!ran.load(Ordering::SeqCst));
    assert_eq!(result["status"], "failed");
}

#[tokio::test]
async fn a_task_enabled_replacement_runs_in_place_of_the_original() {
    let job = queued(true).await;
    let replacement = Tool::new("report", |_: Context, _: Empty| async { "new" }).task(true);

    job.registry.add_tool(replacement).unwrap();
    let result = job.finish().await;

    assert_eq!(harness::result_text(&result), "new");
}

/// Changes the registry after the parent has checked the mounted tool.
struct ReplaceOnDispatch(Arc<AtomicBool>);

impl fastmcp::extension::ServerExtension for ReplaceOnDispatch {
    fn identifier(&self) -> &'static str {
        "test.example/replace"
    }

    async fn intercept_tool_call(
        &self,
        params: protocol::CallToolRequestParams,
        ctx: Context,
        next: fastmcp::extension::ToolCallNext,
    ) -> Result<protocol::CallToolResponse, RequestError> {
        ctx.server()
            .add_tool(forbidden(Arc::clone(&self.0)))
            .unwrap();
        next.run(params, ctx).await
    }
}

#[tokio::test]
async fn a_mount_checks_the_handler_even_after_the_parent_looked_it_up() {
    let ran = Arc::new(AtomicBool::new(false));
    let child = FastMCP::new("child")
        .tool(Tool::new("report", |_: Context, _: Empty| async { "old" }).task(true))
        .extension(ReplaceOnDispatch(Arc::clone(&ran)));
    let owner = FastMCP::new("owner")
        .extension(TasksExtension::new().name(harness::docket_name()))
        .mount(&child, Some("ns"));
    let client = connect(&owner).await;

    let id = start(&client, "ns_report", json!({})).await;
    let result = settle(&client, &id).await;

    assert!(!ran.load(Ordering::SeqCst));
    assert_eq!(result["status"], "failed");
}
