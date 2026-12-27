use std::{
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use rstest::rstest;
use serde_json::json;
use tracing::Level;

use super::support::Captured;
use crate::{
    Context, FastMCP,
    client::Client,
    middleware::{RetryMiddleware, ToolTimeoutMiddleware, builtin::timed_out_message},
    protocol::JsonObject,
    tools::Tool,
};

/// A tool that takes ten seconds, and the count of its starts.
fn slow() -> (Tool, Arc<AtomicUsize>) {
    let starts = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&starts);
    let tool = Tool::new("slow", move |_: Context, _: JsonObject| {
        counted.fetch_add(1, Ordering::SeqCst);
        async {
            tokio::time::sleep(Duration::from_secs(10)).await;
            "done"
        }
    });
    (tool, starts)
}

/// What a call of `slow` returns: whether it failed, and its text.
async fn call_slow(mcp: &FastMCP) -> (bool, String) {
    let client = Client::connect(mcp).await.unwrap();
    let result = client.call_tool_raw("slow", json!({})).await.unwrap();
    client.close().await.unwrap();
    let text = match result.content.first() {
        Some(block) => block.as_text().unwrap().text.clone(),
        None => String::new(),
    };
    (result.is_error == Some(true), text)
}

const TIMED_OUT: &str = "Tool 'slow' execution timed out after 1.0s";

#[tokio::test(start_paused = true)]
async fn a_call_past_the_default_limit_is_a_tool_error() {
    let (tool, _) = slow();
    let mcp = FastMCP::new("s")
        .tool(tool)
        .middleware(ToolTimeoutMiddleware::new().default_limit(Duration::from_secs(1)));

    let outcome = call_slow(&mcp).await;

    assert_eq!(outcome, (true, TIMED_OUT.to_owned()));
}

#[tokio::test(start_paused = true)]
async fn the_timeout_is_logged_as_a_warning() {
    let (captured, _guard) = Captured::start();
    let (tool, _) = slow();
    let mcp = FastMCP::new("s")
        .tool(tool)
        .middleware(ToolTimeoutMiddleware::new().default_limit(Duration::from_secs(1)));

    call_slow(&mcp).await;

    assert_eq!(
        captured.events(),
        [(Level::WARN, "Tool 'slow' timed out after 1.0s".to_owned())]
    );
}

#[rstest]
#[case::no_limit(ToolTimeoutMiddleware::new())]
#[case::longer_for_the_tool(
    ToolTimeoutMiddleware::new().default_limit(Duration::from_secs(1)).tool("slow", Duration::from_secs(20))
)]
#[case::lifted_for_the_tool(
    ToolTimeoutMiddleware::new().default_limit(Duration::from_secs(1)).unlimited("slow")
)]
#[tokio::test(start_paused = true)]
async fn a_call_within_its_limit_is_untouched(#[case] middleware: ToolTimeoutMiddleware) {
    let (tool, _) = slow();
    let mcp = FastMCP::new("s").tool(tool).middleware(middleware);

    let outcome = call_slow(&mcp).await;

    assert_eq!(outcome, (false, "done".to_owned()));
}

#[tokio::test(start_paused = true)]
async fn a_tool_limit_ends_the_call_with_the_same_error() {
    let (tool, _) = slow();
    let mcp = FastMCP::new("s").tool(tool.timeout(Duration::from_secs(1)));

    let outcome = call_slow(&mcp).await;

    assert_eq!(outcome, (true, TIMED_OUT.to_owned()));
}

#[tokio::test(start_paused = true)]
async fn a_tool_limit_that_is_not_reached_changes_nothing() {
    let (tool, _) = slow();
    let mcp = FastMCP::new("s").tool(tool.timeout(Duration::from_secs(60)));

    let outcome = call_slow(&mcp).await;

    assert_eq!(outcome, (false, "done".to_owned()));
}

#[rstest]
#[case::middleware(true)]
#[case::tool(false)]
#[tokio::test(start_paused = true)]
async fn a_timed_out_call_is_not_retried(#[case] by_middleware: bool) {
    let (tool, starts) = slow();
    let limit = Duration::from_secs(1);
    let mcp = if by_middleware {
        FastMCP::new("s")
            .tool(tool)
            .middleware(RetryMiddleware::new())
            .middleware(ToolTimeoutMiddleware::new().default_limit(limit))
    } else {
        FastMCP::new("s")
            .tool(tool.timeout(limit))
            .middleware(RetryMiddleware::new())
    };

    call_slow(&mcp).await;

    assert_eq!(starts.load(Ordering::SeqCst), 1);
}

#[rstest]
#[case::whole_seconds(Duration::from_secs(5), "Tool 'x' execution timed out after 5.0s")]
#[case::fraction(Duration::from_millis(20), "Tool 'x' execution timed out after 0.02s")]
fn the_message_writes_seconds_as_python_does(#[case] limit: Duration, #[case] text: &str) {
    assert_eq!(timed_out_message("x", limit), text);
}

/// The limit of the blocking tests.  They run in real time, because the
/// paused clock does not advance while a blocking task is pending.  Each
/// outcome is the same however long the limit is.
const SHORT: Duration = Duration::from_millis(20);

fn blocking_timed_out() -> String {
    timed_out_message("slow", SHORT)
}

/// A `blocking` tool that stops when its call is cancelled, and reports
/// that on `stopped`.  `limit` is its own time limit.
fn cooperative(limit: Option<Duration>) -> (Tool, std::sync::mpsc::Receiver<()>) {
    let (stopped, signal) = std::sync::mpsc::channel();
    let stopped = std::sync::Mutex::new(stopped);
    let stopped = Arc::new(stopped);
    let tool = Tool::new("slow", move |ctx: Context, _: JsonObject| {
        let stopped = Arc::clone(&stopped);
        async move {
            crate::__private::spawn_blocking(move || {
                while !ctx.is_cancelled() {
                    std::thread::yield_now();
                }
                stopped.lock().unwrap().send(()).unwrap();
            })
            .await
        }
    });
    (
        limit.map_or(tool.clone(), |limit| tool.timeout(limit)),
        signal,
    )
}

/// Waits for the tool to report, giving up after ten seconds so that a
/// tool that never stops fails the test.
async fn stopped(signal: std::sync::mpsc::Receiver<()>) -> bool {
    tokio::task::spawn_blocking(move || signal.recv_timeout(Duration::from_secs(10)).is_ok())
        .await
        .unwrap()
}

#[tokio::test]
async fn a_blocking_tool_sees_its_tool_limit_as_a_cancellation() {
    let (tool, signal) = cooperative(Some(SHORT));
    let mcp = FastMCP::new("s").tool(tool);

    let outcome = call_slow(&mcp).await;

    assert_eq!(
        (outcome, stopped(signal).await),
        ((true, blocking_timed_out()), true)
    );
}

#[tokio::test]
async fn a_blocking_tool_sees_the_middleware_limit_as_a_cancellation() {
    let (tool, signal) = cooperative(None);
    let mcp = FastMCP::new("s")
        .tool(tool)
        .middleware(ToolTimeoutMiddleware::new().default_limit(SHORT));

    let outcome = call_slow(&mcp).await;

    assert_eq!(
        (outcome, stopped(signal).await),
        ((true, blocking_timed_out()), true)
    );
}

/// A `blocking` tool that waits for the test to release it, and the count
/// of its starts.
fn held() -> (Tool, Arc<AtomicUsize>, std::sync::mpsc::Sender<()>) {
    let starts = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&starts);
    let (release, gate) = std::sync::mpsc::channel::<()>();
    let gate = Arc::new(std::sync::Mutex::new(gate));
    let tool = Tool::new("slow", move |_: Context, _: JsonObject| {
        counted.fetch_add(1, Ordering::SeqCst);
        let gate = Arc::clone(&gate);
        async move {
            crate::__private::spawn_blocking(move || {
                let _ = gate.lock().unwrap().recv();
                "late"
            })
            .await
        }
    });
    (tool.timeout(SHORT), starts, release)
}

#[tokio::test]
async fn a_timed_out_blocking_tool_is_not_started_again_while_it_runs() {
    let (tool, starts, release) = held();
    let retry = RetryMiddleware::new().retry_if(|_| true);
    let mcp = FastMCP::new("s").tool(tool).middleware(retry);

    let outcome = call_slow(&mcp).await;
    release.send(()).unwrap();

    assert_eq!(
        (outcome, starts.load(Ordering::SeqCst)),
        ((true, blocking_timed_out()), 1)
    );
}

#[test]
fn work_outside_a_tool_call_runs_as_it_is() {
    let work = crate::tools::attempts::counted(|| 5);

    assert_eq!(work(), 5);
}
