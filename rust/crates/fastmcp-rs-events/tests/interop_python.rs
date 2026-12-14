//! Python `FastMCP`'s events client against a Rust events server over
//! Streamable HTTP.  The Python side is `interop/events_python.py`, run
//! with `uv run --script`, which installs the versions pinned in the
//! script.  Every test here is ignored because it needs uv and network
//! access; `just interop` runs them.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{process::Stdio, time::Duration};

use fastmcp::{Context, FastMCP, transport::HttpConfig};
use fastmcp_events::{BoxError, Event, EventType, EventsExtension};
use rstest::rstest;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::{net::TcpListener, process::Command, sync::oneshot, task::JoinHandle};

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/events_python.py"
);

/// A commit was pushed.
#[derive(Serialize, Deserialize, JsonSchema)]
struct Commit {
    repo: String,
    n: u32,
}

#[derive(Serialize, Deserialize, JsonSchema)]
struct ByRepo {
    #[schemars(extend("x-mcp-header" = "Repo"))]
    repo: String,
}

#[expect(clippy::unnecessary_wraps, reason = "a filter's signature")]
fn by_repo(_: &Context, commit: Commit, filter: &ByRepo) -> Result<Option<Commit>, BoxError> {
    Ok((commit.repo == filter.repo).then_some(commit))
}

/// A Rust events server with the event type "commit", filtered by repo,
/// served over HTTP until `stop` is dropped.
struct Server {
    url: String,
    commits: EventType<Commit>,
    start: String,
    stop: oneshot::Sender<()>,
    serving: JoinHandle<Result<(), fastmcp::Error>>,
}

async fn serve(events: EventsExtension) -> Server {
    let commits = events.filtered_event("commit", by_repo).unwrap();
    let start = commits.head().await.unwrap();
    let mcp = FastMCP::new("events").extension(events);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let serving = tokio::spawn(async move {
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });
    Server {
        url,
        commits,
        start,
        stop,
        serving,
    }
}

impl Server {
    async fn stop(self) {
        drop(self.stop);
        self.serving.await.unwrap().unwrap();
    }
}

/// Runs the Python client with `args` and decodes the JSON it prints.  A
/// run bounds the first uv call, which downloads Python's `fastmcp-events`.
async fn python(args: &[&str]) -> Value {
    let mut uv = Command::new("uv");
    uv.args(["run", "--quiet", "--script", SCRIPT])
        .args(args)
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    let output = tokio::time::timeout(Duration::from_secs(300), uv.output())
        .await
        .unwrap()
        .unwrap();
    assert!(
        output.status.success(),
        "the Python client exited with {}",
        output.status
    );
    serde_json::from_slice(&output.stdout).unwrap()
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn pythons_client_lists_rust_event_types() {
    let server = serve(EventsExtension::new()).await;

    let types = python(&["list", &server.url]).await;
    server.stop().await;

    assert_eq!(
        types,
        json!([{
            "name": "commit",
            "delivery": ["poll", "push"],
            "inputSchema": {
                "type": "object",
                "properties": {"repo": {"type": "string", "x-mcp-header": "Repo"}},
                "required": ["repo"],
            },
        }])
    );
}

#[rstest]
#[case::push("push", EventsExtension::new())]
#[case::poll(
    "poll",
    EventsExtension::builder().without_push().poll_interval(Duration::from_millis(100)).build()
)]
#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn pythons_client_receives_rust_events(
    #[case] delivery: &str,
    #[case] events: EventsExtension,
) {
    let server = serve(events).await;
    for (n, repo) in (1..).zip(["api", "web", "api", "api"]) {
        let commit = Commit {
            repo: repo.to_owned(),
            n,
        };
        server
            .commits
            .emit_event(Event::new(commit).id(format!("c{n}")))
            .await
            .unwrap();
    }

    let received = python(&[
        "subscribe",
        &server.url,
        "commit",
        r#"{"repo":"api"}"#,
        &server.start,
        delivery,
        "3",
    ])
    .await;
    let start = server.start.clone();
    server.stop().await;

    let cursor = received["cursor"].as_str().unwrap_or_default();
    assert_eq!(
        (&received["events"], cursor.is_empty(), cursor == start),
        (
            &json!([
                {"id": "c1", "data": {"repo": "api", "n": 1}},
                {"id": "c3", "data": {"repo": "api", "n": 3}},
                {"id": "c4", "data": {"repo": "api", "n": 4}},
            ]),
            false,
            false
        )
    );
}
